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

// Internal implementation of [CPUCores] for Linux.
// Attempts multiple techniques, some of which may include offline cores, not just online.
// This is considered acceptable; see [CPUCores] for justification.
func cpuCores() (int, int, error) {
	// Parse /sys/devices/system/cpu first.
	// Unlike /proc/cpuinfo it's architecture-independent and is structured data.
	// Only return if both physical/logical core counts were returned;
	// physical cores may fail to be fetched.
	physical, logical, err := sysfsCPUCores()
	if err == nil && physical > 0 && logical > 0 {
		return physical, logical, nil
	}

	// Parse /proc/cpuinfo as fallback.
	// Run as a best-effort attempt to fill in missing data.
	cpuinfoPhysical, cpuinfoLogical, err := cpuinfoCPUCores()
	if err == nil {
		if physical == 0 {
			physical = cpuinfoPhysical
		}
		if logical == 0 {
			logical = cpuinfoLogical
		}
	}
	if physical > 0 && logical > 0 {
		return physical, logical, nil
	}

	// If physical cores are still missing, use cpuid's threads per core
	// for a best-effort estimate.
	if logical > 0 {
		if cpuid.CPU.ThreadsPerCore > 0 {
			physical = logical / cpuid.CPU.ThreadsPerCore
		} else {
			physical = logical / 2
		}
		if physical == 0 {
			physical = 1
		}
		return physical, logical, nil
	}

	// Last resort of cpuid, as it only sees the current socket.
	return cpuid.CPU.PhysicalCores, cpuid.CPU.LogicalCores, nil
}

// Returns CPU core information by reading /sys/devices/system/cpu/...
func sysfsCPUCores() (int, int, error) {
	// Retrieve logical cores, which are mapped to CPU IDs.
	cpuIDs, err := sysfsCPUIDs()
	if err != nil {
		return 0, 0, err
	}

	// Retrieve physical cores by making a unique set of (package, CPU ID) mappings.
	uniqueCores := make(map[string]struct{})
	for _, cpuID := range cpuIDs {
		pkgContents, err1 := os.ReadFile(fmt.Sprintf("/sys/devices/system/cpu/cpu%d/topology/physical_package_id", cpuID))
		coreIDContents, err2 := os.ReadFile(fmt.Sprintf("/sys/devices/system/cpu/cpu%d/topology/core_id", cpuID))
		if err1 != nil || err2 != nil {
			// Skip pairs that don't exist.
			continue
		}
		pkgID := strings.TrimSpace(string(pkgContents))
		coreID := strings.TrimSpace(string(coreIDContents))
		// Arbitrary map key to store unique pairs.
		uniqueCores[pkgID+":"+coreID] = struct{}{}
	}

	physicalCores := len(uniqueCores)
	logicalCores := len(cpuIDs)
	return physicalCores, logicalCores, nil
}

// Returns logical core equivalent CPU IDs.
func sysfsCPUIDs() ([]int, error) {
	// Try /sys/devices/system/cpu/online first.
	if onlineContent, err := os.ReadFile("/sys/devices/system/cpu/online"); err != nil {
		ids, err := sysfsOnlineCPUIDs(strings.TrimSpace(string(onlineContent)))
		if err != nil && len(ids) > 0 {
			return ids, nil
		}
	}

	// Fallback to reading /sys/devices/system/cpu/cpuN directories.
	// Because this includes offline CPUs, overcounting may happen as a result.
	// Per [CPUCores] doc comment, we consider this acceptable.
	matches, err := filepath.Glob("/sys/devices/system/cpu/cpu[0-9]*")
	if err != nil {
		return nil, err
	}
	var ids []int
	for _, match := range matches {
		base := filepath.Base(match)
		id, errConv := strconv.Atoi(strings.TrimPrefix(base, "cpu"))
		if errConv == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no CPUs found under /sys/devices/system/cpu")
	}
	return ids, nil
}

// Parses lists like "0-3,5,7-9" into a slice of individual CPU IDs.
func sysfsOnlineCPUIDs(s string) ([]int, error) {
	if s == "" {
		return nil, fmt.Errorf("empty CPU range")
	}
	var cpus []int
	for part := range strings.SplitSeq(s, ",") {
		from, to, isRange := strings.Cut(part, "-")
		if !isRange {
			// Just a number e.g "5".
			val, err := strconv.Atoi(part)
			if err != nil {
				return nil, err
			}
			cpus = append(cpus, val)
			continue
		}
		// It's a range e.g "0-3".
		start, err := strconv.Atoi(from)
		if err != nil {
			return nil, err
		}
		end, err := strconv.Atoi(to)
		if err != nil {
			return nil, err
		}
		for i := start; i <= end; i++ {
			cpus = append(cpus, i)
		}
	}
	return cpus, nil
}

// Fallback implementation of fetching CPU cores on Linux if /sys/devices/system/cpu failed.
// This needs us to do raw string parsing and is architecture-dependent, so attempt a best-effort.
func cpuinfoCPUCores() (int, int, error) {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return 0, 0, err
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))

	logicalCores := 0
	// Unique set of (package, core ID) mappings.
	uniqueCores := make(map[string]struct{})

	var currentPhysID, currentCoreID string
	var hasPhysID, hasCoreID bool

	// Read through blocks in /proc/cpuinfo.
	//
	// Example block:
	//
	//	processor       : 127
	//	...
	//	physical id     : 0
	//	siblings        : 128
	//	core id         : 63
	//	cpu cores       : 64
	//	...
	//	power management: ...
	//
	// Processor blocks are separated with blank lines.
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			// End of block. Log if "physical id" and "core id" were found.
			if hasPhysID && hasCoreID {
				uniqueCores[currentPhysID+":"+currentCoreID] = struct{}{}
			}
			hasPhysID, hasCoreID = false, false
			continue
		}

		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)

		switch key {
		case "processor":
			logicalCores++
		case "physical id":
			currentPhysID, hasPhysID = strings.TrimSpace(val), true
		case "core id":
			currentCoreID, hasCoreID = strings.TrimSpace(val), true
		}
	}

	// Last block may not have had an trailing empty line.
	if hasPhysID && hasCoreID {
		uniqueCores[currentPhysID+":"+currentCoreID] = struct{}{}
	}

	if logicalCores == 0 {
		return 0, 0, fmt.Errorf("no processors found in /proc/cpuinfo")
	}
	physicalCores := len(uniqueCores)
	return physicalCores, logicalCores, nil
}
