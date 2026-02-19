// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package graph

import (
	"fmt"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/resolve"
)

// A TargetVar is the typedef of a variable that a GN target accepts,
// prior to being processed to its internal representation.
type TargetVar interface {
	// ExpectedType returns a placeholder for the type of item this variable references,
	// if applicable. Otherwise, nil.
	ExpectedType() Item
	// Process takes a raw buildfile declaration and processes it into the internal representation.
	Process(*Target, resolve.Value) (ProcessedValue, error)
}

// A StringVar variable accepts single strings e.g.
//
//	depfile = "$target_gen_dir/$target_name.d"
type StringVar struct{}

func (StringVar) ExpectedType() Item { return nil }

func (StringVar) Process(_ *Target, value resolve.Value) (ProcessedValue, error) {
	sv, err := resolve.AsValue[*resolve.StringValue](value)
	if err != nil {
		return nil, err
	}
	return StringValue{
		origin: sv,
		str:    sv.RawGNString(),
	}, nil
}

// A StringListVar variable accepts lists of strings e.g.
//
//	cflags = [ "-fvisibility=default" ]
type StringListVar struct{}

func (StringListVar) ExpectedType() Item { return nil }

func (StringListVar) Process(_ *Target, value resolve.Value) (ProcessedValue, error) {
	lv, err := resolve.AsValue[*resolve.ListValue](value)
	if err != nil {
		return nil, err
	}
	var list []string
	for v := range lv.Values() {
		sv, err := resolve.AsValue[*resolve.StringValue](v)
		if err != nil {
			return nil, err
		}
		list = append(list, sv.RawGNString())
	}
	return StringListValue{
		origin: lv,
		list:   list,
	}, nil
}

// A FileVar variable accepts single files e.g.
//
//	script = "domything.py"
type FileVar struct{}

func (FileVar) ExpectedType() Item { return nil }

func (FileVar) Process(t *Target, value resolve.Value) (ProcessedValue, error) {
	sv, err := resolve.AsValue[*resolve.StringValue](value)
	if err != nil {
		return nil, err
	}
	sourceFile, err := t.label.Dir.ResolveRelativeFile(sv.RawGNString())
	if err != nil {
		return nil, err
	}
	return FileValue{
		origin: sv,
		file:   sourceFile,
	}, nil
}

// A FileListVar variable accepts lists of files e.g.
//
//	inputs = [ "helper_library.py" ]
type FileListVar struct{}

func (FileListVar) ExpectedType() Item { return nil }

func (FileListVar) Process(t *Target, value resolve.Value) (ProcessedValue, error) {
	lv, err := resolve.AsValue[*resolve.ListValue](value)
	if err != nil {
		return nil, err
	}
	var list []fs.SourceFile
	for v := range lv.Values() {
		sv, err := resolve.AsValue[*resolve.StringValue](v)
		if err != nil {
			// TODO: "ERROR Items must be strings (filenames)."
			return nil, err
		}
		sourceFile, err := t.label.Dir.ResolveRelativeFile(sv.RawGNString())
		if err != nil {
			return nil, err
		}
		list = append(list, sourceFile)
	}
	return FileListValue{
		origin: lv,
		list:   list,
	}, nil
}

// A LabelListVar accepts lists of labels e.g.
//
//	deps = [ ":foo", "//bar:baz" ]
type LabelListVar struct {
	Expected Item
}

func (l LabelListVar) ExpectedType() Item { return l.Expected }

func (LabelListVar) Process(t *Target, value resolve.Value) (ProcessedValue, error) {
	// We don't validate ExpectedPlaceholder here because we just return a list of labels.
	// It's up to the Builder to validate the labels point to the correct type of item.
	lv, err := resolve.AsValue[*resolve.ListValue](value)
	if err != nil {
		return nil, err
	}
	var list []environment.LabelWithOrigin
	for v := range lv.Values() {
		sv, err := resolve.AsValue[*resolve.StringValue](v)
		if err != nil {
			return nil, err
		}
		resolvedLabel, err := environment.ResolveLabel(t.label.Dir, t.label.ToolchainLabel(), sv)
		if err != nil {
			return nil, err
		}
		list = append(list, environment.LabelWithOrigin{
			Label:  resolvedLabel,
			Origin: sv.OriginNode(),
		})
	}
	return LabelListValue{
		Origin: lv,
		List:   list,
	}, nil
}

// A ProcessedValue represents a target's variable, after we've converted values such as labels
// into concrete underlying types.
type ProcessedValue interface {
	// value returns the origin AST value.
	value() resolve.Value
}

// StringValue represents a processed string value.
type StringValue struct {
	origin *resolve.StringValue
	str    string
}

func (f StringValue) value() resolve.Value {
	return f.origin
}

// StringListValue represents a processed string list value.
type StringListValue struct {
	origin *resolve.ListValue
	list   []string
}

func (f StringListValue) value() resolve.Value {
	return f.origin
}

// LabelListValue represents a processed label list value.
type LabelListValue struct {
	Origin *resolve.ListValue
	List   []environment.LabelWithOrigin
}

func (f LabelListValue) value() resolve.Value {
	return f.Origin
}

// FileValue represents a processed file value.
type FileValue struct {
	origin *resolve.StringValue
	file   fs.SourceFile
}

func (f FileValue) value() resolve.Value {
	return f.origin
}

// FileListValue represents a processed file list value.
type FileListValue struct {
	origin *resolve.ListValue
	list   []fs.SourceFile
}

func (f FileListValue) value() resolve.Value {
	return f.origin
}

// ProcessedValueAs attempts to cast the value as the specified type, and returns an error if it fails.
func ProcessedValueAs[T ProcessedValue](v ProcessedValue) (T, error) {
	t, ok := v.(T)
	if ok {
		return t, nil
	}
	return t, environment.IllegalStateError{
		Reason: fmt.Sprintf(
			"Tried to use internally-processed value as %T even though it was saved as %T",
			new(T), v),
	}
}
