// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

// Config is an item in the GN dependency graph that represents a named config.
//
// A config can list other configs. We track both the data assigned directly
// on the config, this list of sub-configs, and (when the config is resolved)
// the resulting values of everything merged together. The flatten step
// means we can avoid doing a recursive config walk for every target to compute
// flags.
type Config struct {
	ItemInfo
	Values         map[string]ProcessedValue
	Configs        []*Config
	resolvedValues *ConfigValues
}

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
func (c *ConfigValues) AppendConfigs(configs []*Config) error {
	for _, subConfig := range configs {
		// Notice how we don't need to pass anything down anymore!
		subVals, err := subConfig.ResolvedValues()
		if err != nil {
			return err
		}
		c.AppendValues(subVals)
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

// CompatibleWith checks whether the other item is also a *Config.
func (Config) CompatibleWith(item Item) bool {
	switch item.(type) {
	case *Config:
		return true
	}
	return false
}

// NewConfig generates a config item.
func NewConfig(dir fs.SourceDir, scope *resolve.Scope, toolchain environment.Label, call *parse.FunctionCallNode, nameValue *resolve.StringValue, block *parse.BlockNode) (*Config, error) {
	name := nameValue.RawGNString()
	label := environment.Label{
		Dir:           dir,
		Name:          name,
		ToolchainDir:  toolchain.Dir,
		ToolchainName: toolchain.Name,
	}

	blockScope := scope.NewNestedScope()
	if _, err := resolve.ExecuteNode(block, blockScope); err != nil {
		return nil, err
	}

	cfg := &Config{
		ItemInfo: ItemInfo{
			label:       label,
			definedFrom: call,
		},
		Values: make(map[string]ProcessedValue),
	}

	for varName, targetVar := range configVars {
		if val := blockScope.Value(varName, true); val != nil {
			processed, err := targetVar.Process(label, val)
			if err != nil {
				return nil, err
			}
			cfg.Values[varName] = processed
		}
	}

	err := blockScope.CheckForUnusedVars()
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

// ResolvedValues computes the merged ConfigValues containing this config's values and its sub-configs.
func (c *Config) ResolvedValues() (*ConfigValues, error) {
	if c.resolvedValues != nil {
		return c.resolvedValues, nil
	}

	c.resolvedValues = &ConfigValues{}
	c.resolvedValues.AppendProcessedValues(c.Values)
	if err := c.resolvedValues.AppendConfigs(c.Configs); err != nil {
		return nil, err
	}

	return c.resolvedValues, nil
}

var configVars = map[string]TargetVar{
	"arflags":         StringListVar{},
	"asmflags":        StringListVar{},
	"cflags":          StringListVar{},
	"cflags_c":        StringListVar{},
	"cflags_cc":       StringListVar{},
	"cflags_objc":     StringListVar{},
	"cflags_objcc":    StringListVar{},
	"defines":         StringListVar{},
	"frameworks":      StringListVar{},
	"weak_frameworks": StringListVar{},
	"inputs":          FileListVar{},
	"ldflags":         StringListVar{},
	"rustflags":       StringListVar{},
	"rustenv":         StringListVar{},
	"swiftflags":      StringListVar{},
	"configs":         LabelListVar{Expected: &Config{}}, // configs can have sub-configs
}
