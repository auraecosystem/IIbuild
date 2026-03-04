// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"slices"

	"go.chromium.org/build/gong/gn/build/fs"
)

// ConfigValues holds GN config() values.
type ConfigValues struct {
	Arflags        []string
	Asmflags       []string
	Cflags         []string
	CflagsC        []string
	CflagsCC       []string
	CflagsObjC     []string
	CflagsObjCC    []string
	Defines        []string
	Frameworks     []string
	WeakFrameworks []string
	Ldflags        []string
	Rustflags      []string
	Rustenv        []string
	Swiftflags     []string
	Inputs         []fs.SourceFile
}

// MakeConfigValues creates a new ConfigValues from a map of ProcessedValues.
func MakeConfigValues(values map[string]ProcessedValue) ConfigValues {
	return ConfigValues{
		Arflags:        extractStringList(values, "arflags"),
		Asmflags:       extractStringList(values, "asmflags"),
		Cflags:         extractStringList(values, "cflags"),
		CflagsC:        extractStringList(values, "cflags_c"),
		CflagsCC:       extractStringList(values, "cflags_cc"),
		CflagsObjC:     extractStringList(values, "cflags_objc"),
		CflagsObjCC:    extractStringList(values, "cflags_objcc"),
		Defines:        extractStringList(values, "defines"),
		Frameworks:     extractStringList(values, "frameworks"),
		WeakFrameworks: extractStringList(values, "weak_frameworks"),
		Ldflags:        extractStringList(values, "ldflags"),
		Rustflags:      extractStringList(values, "rustflags"),
		Rustenv:        extractStringList(values, "rustenv"),
		Swiftflags:     extractStringList(values, "swiftflags"),
		Inputs:         extractFileList(values, "inputs"),
	}
}

func extractStringList(values map[string]ProcessedValue, key string) []string {
	if v, ok := values[key]; ok {
		return v.(StringListValue).list
	}
	return nil
}

func extractFileList(values map[string]ProcessedValue, key string) []fs.SourceFile {
	if v, ok := values[key]; ok {
		return v.(FileListValue).list
	}
	return nil
}

// Append appends the values from the other config objects to this one.
func (c *ConfigValues) Append(configDeps ...*Config) error {
	for _, subConfig := range configDeps {
		c.appendValues(subConfig.resolvedValues)
	}
	return nil
}

func (c *ConfigValues) appendValues(appendVals *ConfigValues) {
	if appendVals == nil {
		return
	}
	c.Arflags = appendList(c.Arflags, appendVals.Arflags)
	c.Asmflags = appendList(c.Asmflags, appendVals.Asmflags)
	c.Cflags = appendList(c.Cflags, appendVals.Cflags)
	c.CflagsC = appendList(c.CflagsC, appendVals.CflagsC)
	c.CflagsCC = appendList(c.CflagsCC, appendVals.CflagsCC)
	c.CflagsObjC = appendList(c.CflagsObjC, appendVals.CflagsObjC)
	c.CflagsObjCC = appendList(c.CflagsObjCC, appendVals.CflagsObjCC)
	c.Defines = appendList(c.Defines, appendVals.Defines)
	c.Frameworks = appendList(c.Frameworks, appendVals.Frameworks)
	c.WeakFrameworks = appendList(c.WeakFrameworks, appendVals.WeakFrameworks)
	c.Ldflags = appendList(c.Ldflags, appendVals.Ldflags)
	c.Rustflags = appendList(c.Rustflags, appendVals.Rustflags)
	c.Rustenv = appendList(c.Rustenv, appendVals.Rustenv)
	c.Swiftflags = appendList(c.Swiftflags, appendVals.Swiftflags)
	c.Inputs = appendList(c.Inputs, appendVals.Inputs)
}

func appendList[T any](a, b []T) []T {
	// slices.Concat will always call slices.Grow even if one slice empty
	// https://cs.opensource.google/go/go/+/refs/tags/go1.26.0:src/slices/slices.go;l=426;drc=437323ef7b933255c5c7fbb0775019e95f19b05e
	// so, skip unnecessary alloc
	if len(b) == 0 {
		return a
	}
	return slices.Concat(a, b)
}
