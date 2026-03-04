// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import "go.chromium.org/build/gong/gn/build/fs"

// ConfigValues holds the values (include_dirs, defines, compiler flags, etc.)
// for a given config or target.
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

	Inputs []fs.SourceFile
	// IncludeDirs, FrameworkDirs, LibDirs not added yet as they require DirListVar
	// Libs, Externs not added yet
}

// AppendProcessedValues extracts string and file lists from a values map
// and appends them to this ConfigValues.
func (c *ConfigValues) AppendProcessedValues(values map[string]ProcessedValue) {
	if v, ok := values["arflags"]; ok {
		c.Arflags = appendStringList(c.Arflags, v.(StringListValue).list)
	}
	if v, ok := values["asmflags"]; ok {
		c.Asmflags = appendStringList(c.Asmflags, v.(StringListValue).list)
	}
	if v, ok := values["cflags"]; ok {
		c.Cflags = appendStringList(c.Cflags, v.(StringListValue).list)
	}
	if v, ok := values["cflags_c"]; ok {
		c.CflagsC = appendStringList(c.CflagsC, v.(StringListValue).list)
	}
	if v, ok := values["cflags_cc"]; ok {
		c.CflagsCC = appendStringList(c.CflagsCC, v.(StringListValue).list)
	}
	if v, ok := values["cflags_objc"]; ok {
		c.CflagsObjC = appendStringList(c.CflagsObjC, v.(StringListValue).list)
	}
	if v, ok := values["cflags_objcc"]; ok {
		c.CflagsObjCC = appendStringList(c.CflagsObjCC, v.(StringListValue).list)
	}
	if v, ok := values["defines"]; ok {
		c.Defines = appendStringList(c.Defines, v.(StringListValue).list)
	}
	if v, ok := values["frameworks"]; ok {
		c.Frameworks = appendStringList(c.Frameworks, v.(StringListValue).list)
	}
	if v, ok := values["weak_frameworks"]; ok {
		c.WeakFrameworks = appendStringList(c.WeakFrameworks, v.(StringListValue).list)
	}
	if v, ok := values["ldflags"]; ok {
		c.Ldflags = appendStringList(c.Ldflags, v.(StringListValue).list)
	}
	if v, ok := values["rustflags"]; ok {
		c.Rustflags = appendStringList(c.Rustflags, v.(StringListValue).list)
	}
	if v, ok := values["rustenv"]; ok {
		c.Rustenv = appendStringList(c.Rustenv, v.(StringListValue).list)
	}
	if v, ok := values["swiftflags"]; ok {
		c.Swiftflags = appendStringList(c.Swiftflags, v.(StringListValue).list)
	}
	if v, ok := values["inputs"]; ok {
		c.Inputs = appendFileList(c.Inputs, v.(FileListValue).list)
	}
}

// AppendConfigs resolves any sub-configs found in the values map and appends them.
func (c *ConfigValues) AppendConfigs(configDeps []*Config) error {
	for _, subConfig := range configDeps {
		c.AppendValues(subConfig.resolvedValues)
	}
	return nil
}

// AppendValues appends the values from the given config to this one.
func (c *ConfigValues) AppendValues(appendVals *ConfigValues) {
	c.Arflags = appendStringList(c.Arflags, appendVals.Arflags)
	c.Asmflags = appendStringList(c.Asmflags, appendVals.Asmflags)
	c.Cflags = appendStringList(c.Cflags, appendVals.Cflags)
	c.CflagsC = appendStringList(c.CflagsC, appendVals.CflagsC)
	c.CflagsCC = appendStringList(c.CflagsCC, appendVals.CflagsCC)
	c.CflagsObjC = appendStringList(c.CflagsObjC, appendVals.CflagsObjC)
	c.CflagsObjCC = appendStringList(c.CflagsObjCC, appendVals.CflagsObjCC)
	c.Defines = appendStringList(c.Defines, appendVals.Defines)
	c.Frameworks = appendStringList(c.Frameworks, appendVals.Frameworks)
	c.WeakFrameworks = appendStringList(c.WeakFrameworks, appendVals.WeakFrameworks)
	c.Ldflags = appendStringList(c.Ldflags, appendVals.Ldflags)
	c.Rustflags = appendStringList(c.Rustflags, appendVals.Rustflags)
	c.Rustenv = appendStringList(c.Rustenv, appendVals.Rustenv)
	c.Swiftflags = appendStringList(c.Swiftflags, appendVals.Swiftflags)

	c.Inputs = appendFileList(c.Inputs, appendVals.Inputs)
}

func appendStringList(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	res := make([]string, 0, len(a)+len(b))
	res = append(res, a...)
	res = append(res, b...)
	return res
}

func appendFileList(a, b []fs.SourceFile) []fs.SourceFile {
	if len(b) == 0 {
		return a
	}
	res := make([]fs.SourceFile, 0, len(a)+len(b))
	res = append(res, a...)
	res = append(res, b...)
	return res
}
