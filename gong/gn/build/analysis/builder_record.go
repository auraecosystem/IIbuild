// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import "go.chromium.org/build/gong/gn/parse"

// builderRecord is used by the builder to manage the loading of the dependency
// tree. It holds a reference to an item and links to other records that the
// item depends on, both resolved ones, and unresolved ones.
//
// If a target depends on another one that hasn't been defined yet, we'll make
// a placeholder builderRecord with no item, and try to load the buildfile
// associated with the new item. The item will get filled in when we encounter
// the declaration for the item (or when we're done and realize there are
// undefined items).
type builderRecord struct {
	item Item
	// This record might be created before we receive the item definition (e.g. because another
	// item declared a dependency on this item), so we need to track the expected item type.
	// Afterwards when we see the concrete item, or note another dependency, we can verify that
	// the expected item type still matches.
	expectedType itemType
	// The node that referenced this item.
	referencedFrom parse.Node
	// Whether this item has been resolved.
	resolved bool
	// Dependencies from this item, either resolved or unresolved.
	dependencies map[*builderRecord]struct{}
	dependents   map[*builderRecord]struct{}
	// How many dependencies are not resolved yet.
	// Keep track here instead of checking each dep, so verifying all deps resolved is O(1).
	// When deps are resolved, the builder needs to decrement this num in each dependent.
	unresolvedDeps int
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

func newBuilderRecord(expectedType itemType, referencedFrom parse.Node) *builderRecord {
	return &builderRecord{
		expectedType:   expectedType,
		referencedFrom: referencedFrom,
		resolved:       false,
		dependencies:   make(map[*builderRecord]struct{}),
		dependents:     make(map[*builderRecord]struct{}),
	}
}

// addDep adds the dep if it hasn't been seen, incrementing the unresolved deps count if needed.
func (r *builderRecord) addDep(dep *builderRecord) {
	if _, ok := r.dependencies[dep]; !ok {
		r.dependencies[dep] = struct{}{}
		if !dep.resolved {
			r.unresolvedDeps++
		}
		dep.dependents[r] = struct{}{}
	}
}
