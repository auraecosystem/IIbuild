// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build linux

package host

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/klauspost/cpuid/v2"
)

// cpuCores returns the number of physical and logical CPU cores on the machine,
// independent of any cgroup, processor-group, or CPU affinity restrictions on the
// current process.
func cpuCores() (int, int, error) {
	// Sysfs (/sys/devices/system/cpu) is the primary method because it offers a structured,
	// architecture-neutral representation of the kernel's CPU topology. By mapping
	// physical_package_id and core_id for each online CPU, we can precisely resolve core counts
	// even on complex layouts (e.g. multi-socket configurations or hybrid P/E core architectures)
	// without fragile text parsing.
	phys, log, err := cpuCoresFromSysfs()
	if err == nil && phys > 0 && log > 0 {
		return phys, log, nil
	}

	// If sysfs is not mounted or is restricted (common in lightweight containers, chroots, or sandboxes),
	// we fall back to parsing /proc/cpuinfo. While widely available across runtimes, /proc/cpuinfo is
	// less ideal because it requires parsing text, and its fields (like physical id/core id) are
	// architecture-dependent and may be absent (e.g. on certain ARM64 systems).
	phys, log, err = cpuCoresFromCpuinfo()
	if err == nil && phys > 0 && log > 0 {
		return phys, log, nil
	}

	// If both system filesystems are inaccessible, fall back to executing CPUID instructions
	// via cpuid. This is the last resort because CPUID only queries the local package (socket),
	// meaning it undercounts cores on multi-socket hosts, and it lacks native support on non-x86/x64 systems.
	return cpuid.CPU.PhysicalCores, cpuid.CPU.LogicalCores, nil
}

func readTopologyFile(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(content)), nil
}

func cpuCoresFromSysfs() (int, int, error) {
	var cpuIDs []int
	var err error

	// 1. Try to get online logical CPU IDs
	onlineContent, errRead := os.ReadFile("/sys/devices/system/cpu/online")
	if errRead == nil {
		_, cpuIDs, err = parseCPURanges(strings.TrimSpace(string(onlineContent)))
	}

	// 2. If reading online file fails or returns no cpus, fallback to globbing cpu directories
	if err != nil || len(cpuIDs) == 0 {
		matches, errGlob := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*")
		if errGlob != nil || len(matches) == 0 {
			return 0, 0, fmt.Errorf("failed to read /sys/devices/system/cpu: %w", errRead)
		}
		cpuIDs = nil
		for _, match := range matches {
			base := filepath.Base(match)
			id, errConv := strconv.Atoi(strings.TrimPrefix(base, "cpu"))
			if errConv == nil {
				cpuIDs = append(cpuIDs, id)
			}
		}
	}

	logicalCores := len(cpuIDs)
	if logicalCores == 0 {
		return 0, 0, fmt.Errorf("no CPUs found in sysfs")
	}

	// 3. Query physical package and core IDs for each online CPU
	uniqueCores := make(map[string]struct{})
	for _, cpuID := range cpuIDs {
		pkgPath := fmt.Sprintf("/sys/devices/system/cpu/cpu%d/topology/physical_package_id", cpuID)
		corePath := fmt.Sprintf("/sys/devices/system/cpu/cpu%d/topology/core_id", cpuID)

		pkgID, err1 := readTopologyFile(pkgPath)
		coreID, err2 := readTopologyFile(corePath)

		if err1 == nil && err2 == nil {
			uniqueCores[pkgID+":"+coreID] = struct{}{}
		}
	}

	physicalCores := len(uniqueCores)
	if physicalCores == 0 {
		// Fallback: estimate physical cores if topology info is not accessible
		if cpuid.CPU.ThreadsPerCore > 0 {
			physicalCores = logicalCores / cpuid.CPU.ThreadsPerCore
		} else {
			physicalCores = logicalCores / 2
		}
		if physicalCores == 0 {
			physicalCores = 1
		}
	}

	return physicalCores, logicalCores, nil
}

// parseCPURanges parses lists like "0-3,5,7-9" into a slice of individual CPU IDs and returns the count.
func parseCPURanges(s string) (int, []int, error) {
	if s == "" {
		return 0, nil, fmt.Errorf("empty CPU range")
	}
	var cpus []int
	for part := range strings.SplitSeq(s, ",") {
		if strings.Contains(part, "-") {
			rangeParts := strings.Split(part, "-")
			if len(rangeParts) != 2 {
				return 0, nil, fmt.Errorf("invalid range format: %s", part)
			}
			start, err := strconv.Atoi(rangeParts[0])
			if err != nil {
				return 0, nil, err
			}
			end, err := strconv.Atoi(rangeParts[1])
			if err != nil {
				return 0, nil, err
			}
			for i := start; i <= end; i++ {
				cpus = append(cpus, i)
			}
		} else {
			val, err := strconv.Atoi(part)
			if err != nil {
				return 0, nil, err
			}
			cpus = append(cpus, val)
		}
	}
	return len(cpus), cpus, nil
}

func cpuCoresFromCpuinfo() (int, int, error) {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return 0, 0, err
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	logicalCores := 0
	uniqueCores := make(map[string]struct{})

	var currentPhysID, currentCoreID string
	var hasPhysID, hasCoreID bool

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			// End of a processor block
			if hasPhysID && hasCoreID {
				uniqueCores[currentPhysID+":"+currentCoreID] = struct{}{}
			}
			hasPhysID, hasCoreID = false, false
			continue
		}

		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])

		switch key {
		case "processor":
			logicalCores++
		case "physical id":
			currentPhysID = val
			hasPhysID = true
		case "core id":
			currentCoreID = val
			hasCoreID = true
		}
	}

	// Check the last block in case there wasn't a trailing empty line
	if hasPhysID && hasCoreID {
		uniqueCores[currentPhysID+":"+currentCoreID] = struct{}{}
	}

	if logicalCores == 0 {
		return 0, 0, fmt.Errorf("no processors found in /proc/cpuinfo")
	}

	physicalCores := len(uniqueCores)
	if physicalCores == 0 {
		// Fallback: estimate physical cores if physical id/core id were missing
		if cpuid.CPU.ThreadsPerCore > 0 {
			physicalCores = logicalCores / cpuid.CPU.ThreadsPerCore
		} else {
			physicalCores = logicalCores / 2
		}
		if physicalCores == 0 {
			physicalCores = 1
		}
	}

	return physicalCores, logicalCores, nil
}
