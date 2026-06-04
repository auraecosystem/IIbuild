// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.chromium.org/build/gong/gn/resolve"
)

func convertValueToOutput(val resolve.Value, conversion string) (string, error) {
	switch conversion {
	case "":
		return outputDefault(val), nil
	case "list lines":
		return outputListLines(val)
	case "string":
		return outputString(val), nil
	case "value":
		return outputValue(val), nil
	case "json":
		return outputJSON(val)
	case "scope":
		return outputScope(val)
	default:
		return "", fmt.Errorf("invalid output_conversion: %q", conversion)
	}
}

func isNone(val resolve.Value) bool {
	return val == nil
}

func outputDefault(val resolve.Value) string {
	if isNone(val) {
		return ""
	}
	if _, ok := val.(*resolve.ListValue); ok {
		s, _ := outputListLines(val)
		return s
	}
	return val.RawGNString()
}

func outputListLines(val resolve.Value) (string, error) {
	if isNone(val) {
		return "", nil
	}
	listVal, ok := val.(*resolve.ListValue)
	if !ok {
		return "", fmt.Errorf("value is not a list")
	}
	var sb strings.Builder
	for item := range listVal.Values() {
		sb.WriteString(item.RawGNString())
		sb.WriteString("\n")
	}
	return sb.String(), nil
}

func outputString(val resolve.Value) string {
	if isNone(val) {
		return ""
	}
	if _, ok := val.(*resolve.StringValue); ok {
		return val.RawGNString()
	}
	return `"` + val.RawGNString() + `"`
}

func outputValue(val resolve.Value) string {
	if isNone(val) {
		return ""
	}
	if _, ok := val.(*resolve.StringValue); ok {
		return `"` + val.RawGNString() + `"`
	}
	return val.RawGNString()
}

func outputScope(val resolve.Value) (string, error) {
	if isNone(val) {
		return "", nil
	}
	scopeVal, ok := val.(*resolve.ScopeValue)
	if !ok {
		return "", fmt.Errorf("value is not a scope")
	}
	var sb strings.Builder
	for ident, value := range scopeVal.Values() {
		fmt.Fprintf(&sb, "  %s = %s\n", ident, resolve.GNLiteralRvalue(value))
	}
	return sb.String(), nil
}

func outputJSON(val resolve.Value) (string, error) {
	if isNone(val) {
		return `""`, nil
	}
	var sb strings.Builder
	switch v := val.(type) {
	case *resolve.ScopeValue:
		renderScopeToJSON(&sb, v, 1)
		return sb.String(), nil
	case *resolve.ListValue:
		renderListToJSON(&sb, v, 1)
		return sb.String(), nil
	default:
		return `"` + val.RawGNString() + `"`, nil
	}
}

func indent(sb *strings.Builder, level int) {
	for i := 0; i < level; i++ {
		sb.WriteString("  ")
	}
}

func renderScopeToJSON(sb *strings.Builder, scopeVal *resolve.ScopeValue, level int) {
	sb.WriteString("{\n")
	first := true
	for ident, value := range scopeVal.Values() {
		if !first {
			sb.WriteString(",\n")
		}
		indent(sb, level)
		fmt.Fprintf(sb, "%q: ", ident)
		renderValueToJSON(sb, value, level+1)
		first = false
	}
	sb.WriteString("\n")
	indent(sb, level-1)
	sb.WriteString("}")
}

func renderListToJSON(sb *strings.Builder, listVal *resolve.ListValue, level int) {
	sb.WriteString("[\n")
	first := true
	for value := range listVal.Values() {
		if !first {
			sb.WriteString(",\n")
		}
		indent(sb, level)
		renderValueToJSON(sb, value, level+1)
		first = false
	}
	sb.WriteString("\n")
	indent(sb, level-1)
	sb.WriteString("]")
}

func renderValueToJSON(sb *strings.Builder, val resolve.Value, level int) {
	if isNone(val) {
		sb.WriteString("null")
		return
	}
	switch v := val.(type) {
	case *resolve.ScopeValue:
		renderScopeToJSON(sb, v, level)
	case *resolve.ListValue:
		renderListToJSON(sb, v, level)
	case *resolve.StringValue:
		b, _ := json.Marshal(v.RawGNString())
		sb.Write(b)
	default:
		sb.WriteString(v.RawGNString())
	}
}
