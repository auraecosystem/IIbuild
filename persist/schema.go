// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package persist

import (
	"fmt"
	"hash/fnv"
	"io"
	"reflect"
	"strings"
)

// TODO: Calculate the performance cost of calculating the schema, and come up
// with a way to avoid calling this function if it's expensive.
func SchemaVersion[T any]() uint64 {
	h := fnv.New64()
	var t T
	buildSchemaString(h, reflect.TypeOf(t), make(map[reflect.Type]struct{}))
	return h.Sum64()
}

// SchemaString generates a unique string representation for the schema of a Go data structure.
func SchemaString[T any]() string {
	var sb strings.Builder
	var t T
	buildSchemaString(&sb, reflect.TypeOf(t), make(map[reflect.Type]struct{}))
	return sb.String()
}


// Writer can be either String.Builder or Hash.
// Both always succeed on their writes, so we intentionally ignore errors.
func buildSchemaString(writer io.Writer, t reflect.Type, visited map[reflect.Type]struct{}) {
	if t == nil {
		return
	}

	switch t.Kind() {
	case reflect.Struct:
		method, ok := reflect.PointerTo(t).MethodByName("Get")
		if ok && method.Func.Type().NumOut() == 1 {
			ret := method.Func.Type().Out(0)
			switch ret.Kind() {
			case reflect.Slice:
				io.WriteString(writer, "Slice[")
				buildSchemaString(writer, ret.Elem(), visited)
				io.WriteString(writer, "]")
			case reflect.Pointer:
				io.WriteString(writer, "Pointer[")
				buildSchemaString(writer, ret.Elem(), visited)
				io.WriteString(writer, "]")
			case reflect.String:
				io.WriteString(writer, "String")
			}
			return
		}

		nFields := t.NumField()
		structName := fmt.Sprintf("%s.%s", t.PkgPath(), t.Name())
		io.WriteString(writer, structName)
		if _, ok := visited[t]; ok {
			// Only expand a struct the first time it's seen.
			return
		}
		visited[t] = struct{}{}

		io.WriteString(writer, "{")
		for i := 0; i < nFields; i++ {
			field := t.Field(i)
			io.WriteString(writer, field.Name)
			io.WriteString(writer, ": ")
			buildSchemaString(writer, field.Type, visited)
			if i != nFields-1 {
				io.WriteString(writer, ", ")
			}
		}
		io.WriteString(writer, "}")
	case reflect.Array:
		io.WriteString(writer, fmt.Sprintf("[%d]", t.Len()))
		buildSchemaString(writer, t.Elem(), visited)
	case reflect.Pointer:
		io.WriteString(writer, "*")
		buildSchemaString(writer, t.Elem(), visited)
	case reflect.Slice:
		io.WriteString(writer, "[]")
		buildSchemaString(writer, t.Elem(), visited)
	case reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64,
		reflect.Complex64, reflect.Complex128, reflect.String:
		io.WriteString(writer, t.Kind().String())
	default:
		// For types that we don't support (eg. map), we don't care about what they're a map of.
		// This is because we don't "serialize" them.
		panic(fmt.Sprintf("Unsupported type: %s", t.String()))
	}
}
