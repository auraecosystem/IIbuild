// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

// Package analysis loads and analyzes GN buildfiles to produce the resolved dependency graph.
package analysis

import (
	"fmt"
	"os"

	"golang.org/x/sync/errgroup"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/syntax"
)

// Builder assembles the GN dependency graph.
//
// The builder is responsible for receiving all item (target, config, toolchain, pool) definitions,
// and triggering loads of their dependencies where necessary.
//
// Item definitions will start in an unresolved state, and once all of their dependencies
// have been resolved, the builder is then responsible for moving them into a resolved state.
type Builder struct {
	loader *Loader
	// Concurrency control for the builder.
	// Unlike C++ GN, which uses a global scheduler for tasks, here the builder
	// owns the scheduling of load/execute tasks.
	eg        errgroup.Group
	itemChan  chan Item
	workCount int
	// All items, resolved or unresolved, are tracked here.
	records map[environment.Label]*builderRecord
}

type builderRecord struct {
	// The item definition. Nil if the item was requested but the definition hasn't been seen yet.
	item Item
	// Keep track of what type of item this is, so that we can check for type mismatches when items are re-referenced.
	itemType itemType
	// The node that referenced this item.
	referencedFrom parse.Node
	// The number of unresolved dependencies this item has requested.
	unresolvedDeps int
	// Whether the item has been resolved.
	resolved bool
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
		loader:   loader,
		itemChan: make(chan Item),
		records:  make(map[environment.Label]*builderRecord),
	}
}

// Run runs the build process.
func (b *Builder) Run(rootBuildFile fs.SourceFile) error {
	b.eg.Go(func() error {
		return b.loader.Load(rootBuildFile, syntax.LocationRange{}, environment.Label{})
	})

	// In the background, watch for all pending work to complete.
	// Once all work is complete, close the item channel.
	var err error
	go func() {
		for {
			err = b.eg.Wait()
			if err != nil || b.workCount == 0 {
				close(b.itemChan)
				return
			}
		}
	}()

	// Keep watching for items to be received.
	for item := range b.itemChan {
		if err != nil {
			return err
		}
		// Increment the work count for the duration of defining the item.
		// Otherwise processing this item will race finishing loading files.
		// If there is no other pending work at any point in the middle of this call,
		// then `eg` would be empty and we'd stop running with an incomplete build.
		b.workCount++
		err = b.itemDefined(item)
		if err != nil {
			return err
		}
		b.workCount--
	}

	return nil
}

func (b *Builder) itemDefined(item Item) error {
	var itemType itemType
	switch item.(type) {
	case *Target:
		itemType = itemTypeTarget
	case *Config:
		itemType = itemTypeConfig
	case *Toolchain:
		itemType = itemTypeToolchain
	case *Pool:
		itemType = itemTypePool
	default:
		return environment.IllegalStateError{
			Reason: fmt.Sprintf("non-exhaustive type switch in builder. got %T", item),
		}
	}

	record, err := b.getOrCreateRecord(item.Label(), item.DefinedFrom(), itemType)
	if err != nil {
		return fmt.Errorf("oh no: %w", err)
	}

	if record.item != nil {
		return fmt.Errorf("duplicate definition")
	}

	record.item = item
	fmt.Fprintf(os.Stderr, "builder is saving item %v\n", item.Label())

	return nil
}

func (b *Builder) getOrCreateRecord(label environment.Label, requestFrom parse.Node, itemType itemType) (*builderRecord, error) {
	record, ok := b.records[label]
	created := false
	if !ok {
		record = &builderRecord{
			itemType:       itemType,
			resolved:       false,
			referencedFrom: requestFrom,
		}
		b.records[label] = record
		created = true
	}

	// Check types, if the record was not just created.
	if !created && record.itemType != itemType {
		err := parse.MakeErrFromNode(requestFrom, syntax.ErrNotImplemented,
			"Item type does not match.",
			fmt.Sprintf(
				`The type of %s here is a %s type but was previously seen as a %s type.

The most common cause is that the label of a config was put
in the deps section of a target (or vice-versa).`,
				label.UserVisibleString(true),
				itemType.String(),
				record.itemType.String()))
		return record, err
	}

	return record, nil
}
