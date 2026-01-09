// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package persist

import (
	"fmt"
	"hash/fnv"
	"io"
	"reflect"
)

// TODO: Calculate the performance cost of calculating the schema, and come up
// with a way to avoid calling this function if it's expensive.
func SchemaVersion[T any]() uint64 {
	h := fnv.New64()
	var t T
	buildSchemaString(h, reflect.TypeOf(t), make(map[reflect.Type]struct{}))
	return h.Sum64()
}

// Writer can be either String.Builder or Hash.
// Both always succeed on their writes, so we intentionally ignore errors.
func buildSchemaString(writer io.Writer, t reflect.Type, visited map[reflect.Type]struct{}) {
	if t == nil {
		return
	}

	switch t.Kind() {
	case reflect.Ptr:
		io.WriteString(writer, "*")
		buildSchemaString(writer, t.Elem(), visited)
	case reflect.Struct:
		nFields := t.NumField()
		io.WriteString(writer, fmt.Sprintf("%s.%s", t.PkgPath(), t.Name()))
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
	case reflect.Slice:
		io.WriteString(writer, "[]")
		buildSchemaString(writer, t.Elem(), visited)
	case reflect.Array:
		io.WriteString(writer, fmt.Sprintf("[%d]", t.Len()))
		buildSchemaString(writer, t.Elem(), visited)
	default:
		// For types that we don't suppport (eg. map), we don't care about what they're a map of.
		// This is because we don't "serialize" them.
		io.WriteString(writer, t.Kind().String())
	}
}
