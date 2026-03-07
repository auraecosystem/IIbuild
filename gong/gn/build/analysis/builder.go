// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package analysis loads and analyzes GN buildfiles to produce the resolved dependency graph.
package analysis

import (
	"fmt"
	"iter"
	"maps"
	"os"
	"slices"
	"strings"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/parse"
)

// Builder assembles the GN dependency graph.
//
// The builder is responsible for receiving all item (target, config, toolchain, pool) definitions,
// and requesting loads of their dependencies where necessary.
//
// Item records will start in an unresolved state.
type Builder struct {
	loader *Loader
	// All items, resolved or unresolved, are tracked here.
	records map[environment.Label]*builderRecord
	// Temporarily only support one toolchain.
	seenDefaultToolchain bool
}

// MakeBuilder constructs a new builder.
func MakeBuilder(loader *Loader) Builder {
	return Builder{
		loader:  loader,
		records: make(map[environment.Label]*builderRecord),
	}
}

// GetToolchain retrieves a resolved toolchain from the builder.
// If the toolchain is not found or not resolved, it returns false.
func (b *Builder) GetToolchain(label environment.Label) (*graph.Toolchain, bool) {
	record, ok := b.records[label]
	if !ok || record.state != itemStateResolved {
		return nil, false
	}
	toolchain, ok := record.item.(*graph.Toolchain)
	return toolchain, ok
}

func (b *Builder) recursiveSetShouldGenerate(record *builderRecord, force bool) {
	if !record.shouldGenerate {
		record.shouldGenerate = true
		// In C++ GN, this also calls resolved_and_generated_callback_ if it was already resolved.
	} else if !force {
		return
	}

	for dep := range record.dependencies {
		if !dep.shouldGenerate {
			b.recursiveSetShouldGenerate(dep, false)
		}
	}
}

// CheckForBadItems returns an error if any items in the graph are unresolved.
func (b *Builder) CheckForBadItems() error {
	var errs []string
	var trace func(r *builderRecord, path []*builderRecord) string
	trace = func(r *builderRecord, path []*builderRecord) string {
		for _, p := range path {
			if p == r {
				return "<cycle>"
			}
		}
		path = append(path, r)
		if len(r.dependents) == 0 {
			var names []string
			for _, p := range path {
				names = append(names, p.item.Label().UserVisibleString(true))
			}
			return strings.Join(names, " <- ")
		}
		var paths []string
		for dep := range r.dependents {
			paths = append(paths, trace(dep, path))
		}
		return strings.Join(paths, "\n")
	}

	for label, record := range b.records {
		if !record.shouldGenerate {
			continue // Skip checking targets that aren't depended on by the default toolchain
		}
		if record.state == itemStateUndefined {
			errs = append(errs, fmt.Sprintf("Missing dependency: %s\nTrace:\n%s", label.UserVisibleString(true), trace(record, nil)))
		} else if record.state == itemStateUnresolved {
			errs = append(errs, fmt.Sprintf("Unresolved dependency: %s (waiting on %d deps, including toolchain)\nTrace:\n%s", label.UserVisibleString(true), record.unresolvedDeps, trace(record, nil)))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("bad items found:\n%s", strings.Join(errs, "\n\n"))
	}
	return nil
}

// GetAllResolvedGeneratedTargets returns all Target items that are resolved and marked to be generated.
// The list is sorted by label.
func (b *Builder) GetAllResolvedGeneratedTargets() []*graph.Target {
	var targets []*graph.Target
	for _, record := range b.records {
		if record.shouldGenerate && record.state == itemStateResolved {
			if target, ok := record.item.(*graph.Target); ok {
				targets = append(targets, target)
			}
		}
	}
	slices.SortFunc(targets, func(a, b *graph.Target) int {
		return a.Label().Compare(b.Label())
	})
	return targets
}

// GetAllResolvedGeneratedToolchains returns all Toolchain items that are resolved and marked to be generated.
// The list is sorted by label.
func (b *Builder) GetAllResolvedGeneratedToolchains() []*graph.Toolchain {
	var results []*graph.Toolchain
	for _, record := range b.records {
		if record.shouldGenerate && record.state == itemStateResolved {
			if tc, ok := record.item.(*graph.Toolchain); ok {
				results = append(results, tc)
			}
		}
	}
	slices.SortFunc(results, func(a, b *graph.Toolchain) int {
		return a.Label().Compare(b.Label())
	})
	return results
}

// RecordDefinedItem receives an item definition, normally created by loading buildfiles.
//
// Returns ONE of the following:
//   - If the item has newly-discovered dependencies that the builder hasn't seen yet,
//     a slice of labels to these deps (and the origin of each dep for error-reporting
//     purposes), OR
//   - If the item's dependencies are fully resolved, a slice of item(s) that were
//     successfully resolved (this allows callers to eagerly collect resolved items,
//     rather than waiting til the build graph is fully resolved), including the item
//     itself, OR
//   - An error if there was an issue updating the builder's records.
//
// Callers of this function are responsible for loading the buildfile(s) containing the deps
// requested.
func (b *Builder) RecordDefinedItem(item graph.Item) ([]environment.LabelWithOrigin, []graph.Item, error) {
	// If there were items waiting for this one to be defined, a record already exists.
	// Try to get the existing record, else create a new record.
	label := item.Label()
	record, ok := b.records[label]
	if ok {
		// Check types, if the record was not just created.
		if !record.item.CompatibleWith(item) {
			return nil, nil, ItemTypeMismatchError{
				OriginNode:        parse.OriginNode{Node: item.DefinedFrom()},
				label:             label,
				itemOrPlaceholder: item,
				existingRecord:    record,
			}
		}
		// Check that it's not been already defined.
		if record.state != itemStateUndefined {
			return nil, nil, ItemRedefinedError{
				previousOrigin: record.item.DefinedFrom(),
				duplicateItem:  item,
			}
		}
		// Verified undefined item of same type, therefore safe to record.
		record.item = item
	} else {
		// No record yet, need to create with this item.
		b.records[label] = newBuilderRecord(label, item, item.DefinedFrom())
		record = b.records[label]
	}

	// Obtained a record in undefined state, now ready to move into unresolved state.
	record.state = itemStateUnresolved

	// Do target-specific dependency setup.
	switch i := item.(type) {
	case *graph.Target:
		return b.targetDefined(i, record)
	case *graph.Config:
		return b.configDefined(i, record)
	case *graph.Toolchain:
		return b.toolchainDefined(i, record)
	}
	return nil, nil, fmt.Errorf("don't know how to handle %T item yet", item)
}

func (b *Builder) targetDefined(target *graph.Target, record *builderRecord) ([]environment.LabelWithOrigin, []graph.Item, error) {
	var unresolvedDeps []environment.LabelWithOrigin

	// Find all variables in this target that references labels.
	for _, varName := range slices.Sorted(maps.Keys(target.Schema.Vars)) {
		varType := target.Schema.Vars[varName]
		expectedPlaceholder := varType.ExpectedItems()
		if expectedPlaceholder == nil {
			continue
		}
		val, ok := target.Values[varName]
		if !ok {
			continue
		}
		for dep := range val.Labels() {
			if dep.Label == (environment.Label{}) {
				fmt.Printf("!!! EMPTY label during parsing target var %s ! Origin: %v\n", varName, dep.Origin)
			}
			depRecord, err := b.recordFor(dep.Label, dep.Origin, expectedPlaceholder)
			if err != nil {
				return nil, nil, err
			}
			if depRecord.state != itemStateResolved {
				unresolvedDeps = append(unresolvedDeps, dep)
			}
			record.addDep(depRecord)
		}
	}

	// If this target's toolchain hasn't been resolved, add it to the requested deps.
	toolchainDep := environment.LabelWithOrigin{
		Label:  target.Label().ToolchainLabel(),
		Origin: target.DefinedFrom(),
	}
	if toolchainDep.Label == (environment.Label{}) {
		fmt.Printf("!!! Target %s HAS EMPTY TOOLCHAIN! Target label: %#v\n", target.Label().UserVisibleString(true), target.Label())
	}
	toolchainRec, err := b.recordFor(toolchainDep.Label, toolchainDep.Origin, &graph.Toolchain{})
	if err != nil {
		return nil, nil, err
	}
	if toolchainRec.state != itemStateResolved {
		unresolvedDeps = append(unresolvedDeps, toolchainDep)
	}
	record.addDep(toolchainRec)

	if record.shouldGenerate || target.Label().ToolchainLabel() == b.loader.DefaultToolchain() {
		b.recursiveSetShouldGenerate(record, true)
	}

	// Return with the unresolved deps if we have any.
	if record.unresolvedDeps > 0 {
		return unresolvedDeps, nil, nil
	}

	// Otherwise we can immediately try to resolve this target.
	allResolved, err := b.resolveTarget(target, record)
	if err != nil {
		return nil, nil, err
	}
	return nil, allResolved, nil
}

func (b *Builder) configDefined(config *graph.Config, record *builderRecord) ([]environment.LabelWithOrigin, []graph.Item, error) {
	var unresolvedDeps []environment.LabelWithOrigin

	// Find all configs referenced by this config.
	if configsVal, ok := config.DefinedValues["configs"]; ok {
		llv, err := graph.ProcessedValueAs[graph.LabelListValue](configsVal)
		if err != nil {
			return nil, nil, err
		}
		for _, dep := range llv.List {
			depRecord, err := b.recordFor(dep.Label, dep.Origin, &graph.Config{})
			if err != nil {
				return nil, nil, err
			}
			if depRecord.state != itemStateResolved {
				unresolvedDeps = append(unresolvedDeps, dep)
			}
			record.addDep(depRecord)
		}
	}

	if record.unresolvedDeps > 0 {
		return unresolvedDeps, nil, nil
	}

	allResolved, err := b.resolveConfig(config, record)
	if err != nil {
		return nil, nil, err
	}
	return nil, allResolved, nil
}

func (b *Builder) resolveConfig(config *graph.Config, record *builderRecord) ([]graph.Item, error) {
	// TODO: can dedup with target since it needs to resolve configs too?
	var configDeps []*graph.Config
	if configsVal, ok := config.DefinedValues["configs"]; ok {
		llv, err := graph.ProcessedValueAs[graph.LabelListValue](configsVal)
		if err != nil {
			return nil, err
		}
		for _, lbl := range llv.List {
			rec, ok := b.records[lbl.Label]
			if !ok {
				return nil, environment.IllegalStateError{
					Reason: fmt.Sprintf("Config has dep on unrecorded config %s", lbl.Label.UserVisibleString(true)),
				}
			}
			if rec.state != itemStateResolved {
				return nil, environment.IllegalStateError{
					Reason: fmt.Sprintf("Config has dep on unresolved config %s", lbl.Label.UserVisibleString(true)),
				}
			}
			switch i := rec.item.(type) {
			case *graph.Config:
				configDeps = append(configDeps, i)
			default:
				return nil, environment.IllegalStateError{
					Reason: "Builder constructed graph with config dep pointing at non-config",
				}
			}
		}
	}

	_, err := config.Resolve(configDeps)
	if err != nil {
		return nil, err
	}
	record.state = itemStateResolved

	// Recursively update everybody waiting on this item to be resolved.
	allResolved := []graph.Item{config}
	for dependent := range record.dependents {
		dependent.unresolvedDeps--
		if dependent.unresolvedDeps > 0 {
			continue
		}
		switch dependentItem := dependent.item.(type) {
		case *graph.Target:
			resolved, err := b.resolveTarget(dependentItem, dependent)
			if err != nil {
				return nil, err
			}
			allResolved = append(allResolved, resolved...)
		case *graph.Config:
			resolved, err := b.resolveConfig(dependentItem, dependent)
			if err != nil {
				return nil, err
			}
			allResolved = append(allResolved, resolved...)
		default:
			return nil, environment.IllegalStateError{
				Reason: "Builder constructed graph with invalid dep on config",
			}
		}
	}
	return allResolved, nil
}

// TODO: Support more than one toolchain fully.
func (b *Builder) toolchainDefined(toolchain *graph.Toolchain, record *builderRecord) ([]environment.LabelWithOrigin, []graph.Item, error) {
	b.seenDefaultToolchain = true
	
	if record.shouldGenerate || toolchain.Label() == b.loader.DefaultToolchain() {
		b.recursiveSetShouldGenerate(record, true)
	}
	record.state = itemStateResolved


	// Recursively update everybody waiting on this item to be resolved.
	allResolved := []graph.Item{toolchain}
	for dependent := range record.dependents {
		dependent.unresolvedDeps--
		if dependent.unresolvedDeps > 0 {
			continue
		}
		switch dependentItem := dependent.item.(type) {
		case *graph.Target:
			resolved, err := b.resolveTarget(dependentItem, dependent)
			if err != nil {
				return nil, nil, err
			}
			allResolved = append(allResolved, resolved...)
		default:
			fmt.Fprintf(os.Stderr, "don't know how to resolve %T items yet, skipping\n", dependentItem)
		}
	}
	return nil, allResolved, nil
}

// resolveTarget attempts to resolve the target, recursively resolving dependents if found.
// All resolved targets are returned.
func (b *Builder) resolveTarget(target *graph.Target, record *builderRecord) ([]graph.Item, error) {
	if target.Schema == nil {
		return nil, environment.IllegalStateError{
			Reason: "Attempted to resolve target without schema",
		}
	}
	if target.Schema.Resolver == nil {
		fmt.Fprintf(os.Stderr, "ignoring target %v for now since no resolver...\n", target.Label().UserVisibleString(false))
		return nil, nil
	}

	// Determine the outdir for the target.
	outDir := target.OutDir(b.loader.buildSettings, b.loader.buildSettings.DefaultToolchain)

	// Resolve the config values for this target.
	// Note that configs apply after the values set on a target.
	// TODO: can dedup with config resolver?
	configValues, err := graph.MakeConfigValues(target.Values)
	if err != nil {
		return nil, err
	}
	var configDeps []*graph.Config
	if configsVal, ok := target.Values["configs"]; ok {
		llv, err := graph.ProcessedValueAs[graph.LabelListValue](configsVal)
		if err != nil {
			return nil, err
		}
		for _, lbl := range llv.List {
			rec, ok := b.records[lbl.Label]
			if !ok {
				return nil, environment.IllegalStateError{
					Reason: fmt.Sprintf("Target has dep on unrecorded config %s", lbl.Label.UserVisibleString(true)),
				}
			}
			if rec.state != itemStateResolved {
				return nil, environment.IllegalStateError{
					Reason: fmt.Sprintf("Target has dep on unresolved config %s", lbl.Label.UserVisibleString(true)),
				}
			}
			switch i := rec.item.(type) {
			case *graph.Config:
				configDeps = append(configDeps, i)
			default:
				return nil, environment.IllegalStateError{
					Reason: "Builder constructed graph with config dep pointing at non-config",
				}
			}
		}
	}
	if err := configValues.Append(configDeps...); err != nil {
		return nil, err
	}

	// Finally, the target resolver can be called.
	result, err := target.Schema.Resolver(graph.ResolverContext{
		ConfigValues: configValues,
		DeclareTool: func(tool string, source fs.SourceFile, inputs []fs.SourceFile, orderOnlyDeps []fs.OutputPath, outputName string, expansions map[string]string) (fs.OutputPath, error) {
			return target.DeclareTool(outDir, tool, source, inputs, orderOnlyDeps, outputName, expansions)
		},
		DeclareScript: func(script fs.SourceFile, args, outputs []string, inputs []fs.SourceFile, depfile string, rspfileContent []string) ([]fs.OutputPath, error) {
			return target.DeclareScript(outDir, script, args, outputs, inputs, depfile, rspfileContent)
		},
		DeclareScriptForeach: func(script fs.SourceFile, args []string, sources []fs.SourceFile, outputPatterns []string, depfile string) ([]fs.OutputPath, error) {
			return target.DeclareScriptForeach(outDir, script, args, sources, outputPatterns, depfile)
		},
		DeclareCopy: func(sources []fs.SourceFile, outputPatterns []string) ([]fs.OutputPath, error) {
			return target.DeclareCopy(outDir, sources, outputPatterns)
		},
		DeclareOutputs: func(sources []fs.SourceFile, outputPatterns []string) ([]fs.OutputPath, error) {
			return target.DeclareOutputs(outDir, sources, outputPatterns)
		},
		LabelKeyedStringMapFor: target.LabelKeyedStringMapFor,
		StringFor:              target.StringFor,
		StringsFor:             target.StringsFor,
		BoolFor:                target.BoolFor,
		SourceFileFor:          target.SourceFileFor,
		SourceFilesFor:         target.SourceFilesFor,
		ResolvedTargetsFor: func(varName string) iter.Seq2[graph.Resolution, error] {
			return func(yield func(graph.Resolution, error) bool) {
				deps, err := target.LabelsFor(varName)
				if err != nil {
					yield(graph.Resolution{}, err)
					return
				}
				for _, dep := range deps {
					depRecord, err := b.recordFor(dep.Label, dep.Origin, &graph.Target{})
					if err != nil {
						yield(graph.Resolution{}, err)
						return
					}
					if depRecord.state != itemStateResolved {
						yield(graph.Resolution{}, environment.IllegalStateError{Reason: "unresolved dep found"})
						return
					}
					switch t := depRecord.item.(type) {
					case *graph.Target:
						if !yield(t.Resolution, nil) {
							return
						}
					default:
						yield(graph.Resolution{}, ItemTypeMismatchError{
							OriginNode:        parse.OriginNode{Node: dep.Origin},
							label:             t.Label(),
							itemOrPlaceholder: &graph.Target{},
							existingRecord:    depRecord,
						})
						return
					}
				}
			}
		},
	})
	if err != nil {
		return nil, err
	}
	target.Resolution.Label = target.Label()
	target.Resolution.Metadata = result
	record.state = itemStateResolved

	// Recursively update everybody waiting on this item to be resolved.
	allResolved := []graph.Item{target}
	for dependent := range record.dependents {
		dependent.unresolvedDeps--
		if dependent.unresolvedDeps > 0 {
			continue
		}
		switch dependentTarget := dependent.item.(type) {
		case *graph.Target:
			resolved, err := b.resolveTarget(dependentTarget, dependent)
			if err != nil {
				return nil, err
			}
			allResolved = append(allResolved, resolved...)
		default:
			return nil, environment.IllegalStateError{
				Reason: "Builder constructed graph with non-target dep on target",
			}
		}
	}
	return allResolved, nil
}

// GetToolchain returns the toolchain object if it has been marked as resolved,
// or false if it is not resolved yet or doesn't exist.
// func (b *Builder) GetToolchain(label environment.Label) (*graph.Toolchain, bool) { ... } (implemented above)

// recordFor returns the record associated with the given label. Checks
// that if we already have references for it, the type matches. If no record
// exists yet, a new one will be created.
//
// If any of the conditions fail, the return value will be nil and the error
// will be set. requestFrom is used as the source of the error.
func (b *Builder) recordFor(label environment.Label, requestFrom parse.Node, itemOrPlaceholder graph.Item) (*builderRecord, error) {
	if record, ok := b.records[label]; ok {
		// Check types, if the record was not just created.
		if !record.item.CompatibleWith(itemOrPlaceholder) {
			return nil, ItemTypeMismatchError{
				OriginNode:        parse.OriginNode{Node: requestFrom},
				label:             label,
				itemOrPlaceholder: itemOrPlaceholder,
				existingRecord:    record,
			}
		}
		return record, nil
	}
	b.records[label] = newBuilderRecord(label, itemOrPlaceholder, requestFrom)
	return b.records[label], nil
}

// DumpUnresolved prints a diagnostic block of all unresolved items in the builder.
// It uses os.Stderr to bypass normal info logging.
func (b *Builder) DumpUnresolved() {
	unresolved := 0
	for _, rec := range b.records {
		if rec.state != itemStateResolved && rec.item != nil && rec.shouldGenerate { // skip itemOrPlaceholder? No wait, rec.item is Item.
			unresolved++
		}
	}
	if unresolved == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "DumpUnresolved: %d required items remain unresolved.\n", unresolved)
	for _, rec := range b.records {
		if rec.state != itemStateResolved && rec.item != nil && rec.shouldGenerate {
			var typeName string
			switch rec.item.(type) {
			case *graph.Target:
				typeName = "target"
			case *graph.Config:
				typeName = "config"
			case *graph.Toolchain:
				typeName = "toolchain"
			case *graph.Pool:
				typeName = "pool"
			default:
				typeName = "unknown"
			}
			fmt.Fprintf(os.Stderr, "  %s %s (waiting on %d deps)\n", typeName, rec.item.Label().UserVisibleString(true), rec.unresolvedDeps)
			for depRec := range rec.dependencies {
				if depRec.state != itemStateResolved {
					fmt.Fprintf(os.Stderr, "    -> %s\n", depRec.label.UserVisibleString(true))
				}
			}
		}
	}
}
