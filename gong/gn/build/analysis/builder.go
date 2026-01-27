// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package analysis loads and analyzes GN buildfiles to produce the resolved dependency graph.
package analysis

import (
	"fmt"
	"os"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
)

// Builder assembles the GN dependency graph.
//
// The builder is responsible for receiving all item (target, config, toolchain, pool) definitions,
// and requesting loads of their dependencies where necessary.
//
// Item definitions will start in an unresolved state.
type Builder struct {
	loader *Loader
	// All items, resolved or unresolved, are tracked here.
	records map[environment.Label]*builderRecord
}

type itemType int

const (
	itemTypeTarget itemType = iota
	itemTypeConfig
	itemTypeToolchain
	itemTypePool
)

// String returns a user-ready name for the given type. e.g. "target".
func (t itemType) String() string {
	switch t {
	case itemTypeTarget:
		return "target"
	case itemTypeConfig:
		return "config"
	case itemTypeToolchain:
		return "toolchain"
	case itemTypePool:
		return "pool"
	default:
		return "unknown"
	}
}

// MakeBuilder constructs a new builder.
func MakeBuilder(loader *Loader) Builder {
	return Builder{
		loader:  loader,
		records: make(map[environment.Label]*builderRecord),
	}
}

// ItemDefined receives an item that has been defined from the Loader.
// Returns an error if defining the item fails.
func (b *Builder) ItemDefined(item Item) error {
	record, err := b.getOrCreateRecord(item.Label(), item.DefinedFrom(), item.itemType())
	if err != nil {
		return err
	}

	// Check that it's not been already defined.
	if record.item != nil {
		return ItemRedefinedError{
			previousOrigin: record.item.DefinedFrom(),
			duplicateItem:  item,
		}
	}

	record.item = item

	// Do target-specific dependency setup.
	switch i := item.(type) {
	case *Target:
		fmt.Fprintf(os.Stderr, "got target %q but placeholder! need to parse this target's configs, non-private deps etc.\n",
			record.item.Label().UserVisibleString(false))
		if err := b.targetDefined(i, record); err != nil {
			return err
		}
	case *Config:
		fmt.Fprintf(os.Stderr, "got config %q but will do nothing yet! need to parse this config's deps.\n",
			record.item.Label().UserVisibleString(false))
	case *Toolchain:
		fmt.Fprintf(os.Stderr, "got toolchain %q but will do nothing yet! need to parse this toolchain's deps and tool() defs.\n",
			record.item.Label().UserVisibleString(false))
	}

	return nil
}

func (b *Builder) targetDefined(target *Target, record *builderRecord) error {
	for _, dep := range target.privateDeps {
		dep, err := b.getOrCreateRecord(dep.Label, dep.Origin, itemTypeTarget)
		if err != nil {
			return err
		}
		record.addDep(dep)
	}
	return nil
}

// getOrCreateRecord returns the record associated with the given label. Checks
// that if we already have references for it, the type matches. If no record
// exists yet, a new one will be created.
//
// If any of the conditions fail, the return value will be nil and the error
// will be set. requestFrom is used as the source of the error.
func (b *Builder) getOrCreateRecord(label environment.Label, requestFrom parse.Node, itemType itemType) (*builderRecord, error) {
	if record, ok := b.records[label]; ok {
		// Check types, if the record was not just created.
		if record.expectedType != itemType {
			return nil, ItemTypeMismatchError{
				OriginNode:    parse.OriginNode{Node: requestFrom},
				label:         label,
				encounteredAs: itemType,
				firstSeenAs:   record.expectedType,
			}
		}
		return record, nil
	}
	b.records[label] = newBuilderRecord(itemType, requestFrom)
	return b.records[label], nil
}
