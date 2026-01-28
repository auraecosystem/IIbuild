// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package persist

import (
	"fmt"
	"io"
	"reflect"
	"strings"
	"unsafe"
)

func debugString(v any, base uintptr) string {
	var sb strings.Builder
	buildObjectString(&sb, reflect.ValueOf(v), base, make(map[uintptr]map[reflect.Type]int), 0)
	return sb.String()
}

func DebugString(v any) string {
	return debugString(v, 0)
}

func newline(writer io.Writer, indent int) {
	io.WriteString(writer, "\n")
	for i := 0; i < indent; i++ {
		io.WriteString(writer, "  ")
	}
}

// Writer can be either String.Builder or Hash.
// Both always succeed on their writes, so we intentionally ignore errors.
func buildObjectString(writer io.Writer, v reflect.Value, base uintptr, visited map[uintptr]map[reflect.Type]int, indent int) {
	t := v.Type()
	if v.IsZero() {
		switch t.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
			io.WriteString(writer, "nil")
		default:
			io.WriteString(writer, "empty")
		}
		return
	}

	seen := func(n int) int {
		// You can see the same pointer as multiple different types
		// eg. given a struct A { b B }, both the pointer to A and to the
		// first element point to the same address.
		ptr := v.Pointer()
		types, ok := visited[ptr]
		if !ok {
			types = make(map[reflect.Type]int)
			visited[ptr] = types
		}
		val := types[t]
		if val < n {
			types[t] = n
		}
		return val
	}
	writeElements := func(nSeen int) {
		if nSeen > 0 {
			io.WriteString(writer, fmt.Sprintf("First %d elements seen elsewhere", nSeen))
		}
		for i := nSeen; i < v.Len(); i++ {
			newline(writer, indent+1)
			io.WriteString(writer, fmt.Sprintf("%d: ", i))
			buildObjectString(writer, v.Index(i), base, visited, indent+1)
			io.WriteString(writer, ",")
		}
		if v.Len() > 0 {
			newline(writer, indent)
		}
	}
	ptrString := func() string {
		if base == 0 {
			// Modern CPUs use a 48 bit address space, which is 12 hex characters.
			return fmt.Sprintf("%012p", v.UnsafePointer())
		} else {
			return fmt.Sprintf("Off[%p]", unsafe.Pointer(v.Pointer()-base))
		}
	}

	handlePointer := func() {
		io.WriteString(writer, fmt.Sprintf("(%s)", ptrString()))
		if seen(1) == 0 {
			buildObjectString(writer, v.Elem(), base, visited, indent)
		}
	}
	handleString := func() {
		if seen(1) == 0 {
			io.WriteString(writer, fmt.Sprintf("(%s)%#v", ptrString(), v.String()))
		} else {
			io.WriteString(writer, fmt.Sprintf("(shared: %s)%#v", ptrString(), v.String()))
		}
	}
	switch t.Kind() {
	case reflect.Ptr:
		handlePointer()
	case reflect.String:
		handleString()
	case reflect.Struct:
		nFields := t.NumField()
		io.WriteString(writer, "{")
		for i := 0; i < nFields; i++ {
			field := t.Field(i)
			if field.IsExported() {
				vField := v.Field(i)
				if !vField.IsZero() {
					newline(writer, indent+1)
					io.WriteString(writer, field.Name)
					io.WriteString(writer, ": ")
					buildObjectString(writer, vField, base, visited, indent+1)
					io.WriteString(writer, ",")
				}
			}
		}
		newline(writer, indent)
		io.WriteString(writer, "}")
	case reflect.Array:
		io.WriteString(writer, fmt.Sprintf("[%d][", v.Len()))
		writeElements(0)
		io.WriteString(writer, "]")
	case reflect.Slice:
		io.WriteString(writer, fmt.Sprintf("[%s:%d:%d][", ptrString(), v.Len(), v.Cap()))
		writeElements(seen(v.Len()))
		io.WriteString(writer, "]")
	default:
		if v.CanInterface() {
			if s, ok := v.Interface().(fmt.Stringer); ok {
				io.WriteString(writer, s.String())
				return
			}
		}
		// For types that we don't support (eg. map), we don't care about what they're a map of.
		// This is because we don't "serialize" them.
		io.WriteString(writer, fmt.Sprintf("%v", v))
	}
}
