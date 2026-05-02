// Copyright 2023 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package shutil

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

// splitSpecials are the bytes Split needs to react to in normal state:
// quoting, escape, separators, and shell metachars (which are an error).
const splitSpecials = "\\\"' \t;&|<>$#`"

// Split splits a command line.
// It would return error for complicated pipe line.
func Split(cmdline string) ([]string, error) {
	var args []string
	// buf and sb are lazily allocated. Most chromium / android commands
	// have no quotes or backslashes, so the buffer is never needed and
	// args are sliced directly out of cmdline.
	var buf *bytes.Buffer
	var sb *bytes.Buffer
	ensureBuf := func() {
		if sb != nil {
			return
		}
		if buf == nil {
			buf = bytes.NewBuffer(make([]byte, 0, len(cmdline)))
		} else {
			buf.Reset()
		}
		sb = buf
	}
	escaped := false
	var qch byte // 0, '"', '\''
	inspace := false
	si := 0
	cmdline = strings.TrimSpace(cmdline)
	i := 0
	for i < len(cmdline) {
		if escaped {
			r, sz := utf8.DecodeRuneInString(cmdline[i:])
			sb.WriteRune(r)
			escaped = false
			i += sz
			si = i
			continue
		}
		if qch != 0 {
			ch := cmdline[i]
			if ch < utf8.RuneSelf {
				if ch == '\\' {
					escaped = true
					i++
					continue
				}
				if qch == ch {
					qch = 0
				} else {
					sb.WriteByte(ch)
				}
				i++
				si = i
				continue
			}
			r, sz := utf8.DecodeRuneInString(cmdline[i:])
			sb.WriteRune(r)
			i += sz
			si = i
			continue
		}
		// Normal state: skip the run of plain bytes up to the next special.
		j := strings.IndexAny(cmdline[i:], splitSpecials)
		if j < 0 {
			if i < len(cmdline) {
				inspace = false
				if sb != nil {
					sb.WriteString(cmdline[i:])
					si = len(cmdline)
				}
			}
			break
		}
		if j > 0 {
			inspace = false
			if sb != nil {
				sb.WriteString(cmdline[i : i+j])
				si = i + j
			}
			i += j
		}
		ch := cmdline[i]
		switch ch {
		case '\\':
			ensureBuf()
			if si < i {
				sb.WriteString(cmdline[si:i])
			}
			inspace = false
			escaped = true
			i++
			si = i
			continue
		case '"', '\'':
			ensureBuf()
			if si < i {
				sb.WriteString(cmdline[si:i])
			}
			inspace = false
			qch = ch
			i++
			si = i
			continue
		case ' ', '\t':
			if inspace {
				i++
				si = i
				continue
			}
			inspace = true
			var arg string
			if sb != nil {
				arg = sb.String()
				sb = nil
			} else if si < i {
				arg = cmdline[si:i]
			}
			i++
			si = i
			args = append(args, arg)
			continue
		case ';', '&', '|', '<', '>', '$', '#', '`':
			return nil, fmt.Errorf("failed to split: cmdline contains shell metachar %c", ch)
		}
	}
	if escaped {
		return nil, fmt.Errorf(`failed to split: end with \-escape`)
	}
	if qch != 0 {
		return nil, fmt.Errorf("failed to split: unclosed quote")
	}
	if sb != nil {
		args = append(args, sb.String())
	} else if si < len(cmdline) {
		args = append(args, cmdline[si:])
	}
	if len(args) >= 1 && strings.Contains(args[0], "=") {
		// if initial args contains =, it would set env var and need to invoke via sh
		// TODO(ukai): parse env overrides?
		return nil, fmt.Errorf("argv[0] is env set %q", args[0])
	}
	return args, nil
}
