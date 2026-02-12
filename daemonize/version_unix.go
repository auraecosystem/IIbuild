// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

//go:build unix
package daemonize

import (
	"fmt"
	"debug/elf"
	"os"
)

func version() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}

	f, err := elf.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	// The Go build ID is stored in a Note section
	note := f.Section(".note.go.buildid")
	if note == nil {
		return "", fmt.Errorf("no buildid section found")
	}

	data, err := note.Data()
	if err != nil {
		return "", err
	}

	// The first 16 bytes are the ELF Note header; 
    // the actual ID starts after the owner name ("Go\x00")
	return string(data[16:]), nil
}

