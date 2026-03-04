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
	resolvedValues *ConfigValues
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
func (c *Config) ResolvedValues(subconfig func(environment.Label) (*Config, error)) (*ConfigValues, error) {
	if c.resolvedValues != nil {
		return c.resolvedValues, nil
	}

	c.resolvedValues = &ConfigValues{}

	// Helper to extract string lists and file lists from Values
	if v, ok := c.Values["arflags"]; ok { c.resolvedValues.Arflags = v.(StringListValue).list }
	if v, ok := c.Values["asmflags"]; ok { c.resolvedValues.Asmflags = v.(StringListValue).list }
	if v, ok := c.Values["cflags"]; ok { c.resolvedValues.Cflags = v.(StringListValue).list }
	if v, ok := c.Values["cflags_c"]; ok { c.resolvedValues.CflagsC = v.(StringListValue).list }
	if v, ok := c.Values["cflags_cc"]; ok { c.resolvedValues.CflagsCC = v.(StringListValue).list }
	if v, ok := c.Values["cflags_objc"]; ok { c.resolvedValues.CflagsObjC = v.(StringListValue).list }
	if v, ok := c.Values["cflags_objcc"]; ok { c.resolvedValues.CflagsObjCC = v.(StringListValue).list }
	if v, ok := c.Values["defines"]; ok { c.resolvedValues.Defines = v.(StringListValue).list }
	if v, ok := c.Values["frameworks"]; ok { c.resolvedValues.Frameworks = v.(StringListValue).list }
	if v, ok := c.Values["weak_frameworks"]; ok { c.resolvedValues.WeakFrameworks = v.(StringListValue).list }
	if v, ok := c.Values["ldflags"]; ok { c.resolvedValues.Ldflags = v.(StringListValue).list }
	if v, ok := c.Values["rustflags"]; ok { c.resolvedValues.Rustflags = v.(StringListValue).list }
	if v, ok := c.Values["rustenv"]; ok { c.resolvedValues.Rustenv = v.(StringListValue).list }
	if v, ok := c.Values["swiftflags"]; ok { c.resolvedValues.Swiftflags = v.(StringListValue).list }
	if v, ok := c.Values["inputs"]; ok { c.resolvedValues.Inputs = v.(FileListValue).list }

	if configsVal, ok := c.Values["configs"]; ok {
		llv := configsVal.(LabelListValue)
		for _, lblWithOrigin := range llv.List {
			subConfig, err := subconfig(lblWithOrigin.Label)
			if err != nil {
				return nil, err
			}
			subVals, err := subConfig.ResolvedValues(subconfig)
			if err != nil {
				return nil, err
			}
			c.resolvedValues.AppendValues(subVals)
		}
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
