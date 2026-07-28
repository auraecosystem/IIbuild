// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package main

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/singlechecker"
)

var Analyzer = &analysis.Analyzer{
	Name: "subtestnames",
	Doc:  "checks that Go subtest names follow https://google.github.io/styleguide/go/decisions#subtest-names",
	Run:  run,
}

func main() {
	singlechecker.Main(Analyzer)
}

func run(pass *analysis.Pass) (interface{}, error) {
	for _, file := range pass.Files {
		filename := pass.Fset.Position(file.Pos()).Filename
		if !strings.HasSuffix(filename, "_test.go") {
			continue
		}

		ast.Inspect(file, func(n ast.Node) bool {
			// Check 1: KeyValueExpr in composite literals (e.g. name: "literal with space/slash")
			if kve, ok := n.(*ast.KeyValueExpr); ok {
				if key, ok := kve.Key.(*ast.Ident); ok && key.Name == "name" {
					if lit, ok := kve.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						val := strings.Trim(lit.Value, "`\"")
						if strings.Contains(val, " ") || strings.Contains(val, "/") {
							pass.Reportf(lit.Pos(), "table case `name` %q contains spaces or slashes per https://google.github.io/styleguide/go/decisions#subtest-names", val)
						}
					}
				}
			}

			// Check 2 & 3: t.Run(...) calls
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}

			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Run" {
				return true
			}
			if len(call.Args) < 1 {
				return true
			}

			nameArg := call.Args[0]

			// Check 2: t.Run(tc.desc, ...) or t.Run(tt.desc, ...)
			if selExpr, ok := nameArg.(*ast.SelectorExpr); ok {
				if selExpr.Sel.Name == "desc" || selExpr.Sel.Name == "description" {
					pass.Reportf(selExpr.Pos(), "uses .%s field instead of .name in t.Run per https://google.github.io/styleguide/go/decisions#subtest-names", selExpr.Sel.Name)
				}
			}

			// Check 3: t.Run("inline string with space or slash", ...)
			if lit, ok := nameArg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				val := strings.Trim(lit.Value, "`\"")
				if strings.Contains(val, " ") || strings.Contains(val, "/") {
					pass.Reportf(lit.Pos(), "subtest name %q contains spaces or slashes per https://google.github.io/styleguide/go/decisions#subtest-names", val)
				}
			}

			return true
		})
	}
	return nil, nil
}

