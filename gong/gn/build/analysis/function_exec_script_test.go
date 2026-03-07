// Copyright 2026 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package analysis

import (
	"os"
	"path/filepath"
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestExecScriptFunction(t *testing.T) {
	// Skip if python3 is not available in PATH.
	// Since we are running in a controlled environment, it should be available.
	// But it is good practice to check.
	// Actually, we'll just run it. If it fails, we'll know.

	tmpDir := t.TempDir()
	scriptContent := `import sys
mode = sys.argv[1]
if mode == "string":
    sys.stdout.write("hello world\n")
elif mode == "list":
    sys.stdout.write("line1\nline2\n")
elif mode == "scope":
    sys.stdout.write("a = 12\nb = \"bar\"\n")
elif mode == "value":
    sys.stdout.write("[1, 2, 3]\n")
`
	scriptPath := filepath.Join(tmpDir, "test_script.py")
	if err := os.WriteFile(scriptPath, []byte(scriptContent), 0755); err != nil {
		t.Fatalf("failed to write script: %v", err)
	}

	buildDirAbs := filepath.Join(tmpDir, "out", "Debug")
	if err := os.MkdirAll(buildDirAbs, 0755); err != nil {
		t.Fatalf("failed to create build dir: %v", err)
	}

	buildDir := mustDir(t, "//out/Debug/")
	defaultToolchain := environment.Label{
		Dir:  mustDir(t, "//toolchain/"),
		Name: "default",
	}

	buildSettings := &environment.BuildSettings{
		RootPath:         tmpDir,
		BuildDir:         buildDir,
		DefaultToolchain: defaultToolchain,
		PythonPath:       "python3",
	}

	f := execScriptFunction{}

	for _, tc := range []struct {
		name      string
		args      []resolve.Value
		wantType  resolve.ValueType
		wantString string // For simple string results.
		wantErr   bool
	}{
		{
			name: "string type",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//test_script.py"),
				resolve.NewOriginlessListValue([]resolve.Value{resolve.NewOriginlessStringValue("string")}),
				resolve.NewOriginlessStringValue("string"),
			},
			wantType:   resolve.ValueTypeString,
			wantString: "hello world\n",
		},
		{
			name: "trim string type",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//test_script.py"),
				resolve.NewOriginlessListValue([]resolve.Value{resolve.NewOriginlessStringValue("string")}),
				resolve.NewOriginlessStringValue("trim string"),
			},
			wantType:   resolve.ValueTypeString,
			wantString: "hello world",
		},
		{
			name: "list lines type",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//test_script.py"),
				resolve.NewOriginlessListValue([]resolve.Value{resolve.NewOriginlessStringValue("list")}),
				resolve.NewOriginlessStringValue("list lines"),
			},
			wantType: resolve.ValueTypeList,
			// We will check list contents manually.
		},
		{
			name: "scope type",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//test_script.py"),
				resolve.NewOriginlessListValue([]resolve.Value{resolve.NewOriginlessStringValue("scope")}),
				resolve.NewOriginlessStringValue("scope"),
			},
			wantType: resolve.ValueTypeScope,
			// We will check scope contents manually.
		},
		{
			name: "value type",
			args: []resolve.Value{
				resolve.NewOriginlessStringValue("//test_script.py"),
				resolve.NewOriginlessListValue([]resolve.Value{resolve.NewOriginlessStringValue("value")}),
				resolve.NewOriginlessStringValue("value"),
			},
			wantType: resolve.ValueTypeList, // [1, 2, 3] is a list.
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := NewSettings(buildSettings, NewImportManager(&fs.InputFileManager{}))
			settings.toolchainLabel = defaultToolchain

			scope := resolve.NewScope(
				&scopeContext{
					settings:  settings,
					sourceDir: mustDir(t, "//"),
				},
				nil,
				nil,
			)

			callNode := &parse.FunctionCallNode{
				Function: syntax.MakeToken(syntax.TokenIdentifier, "exec_script"),
			}

			got, err := f.Run(scope, callNode, tc.args)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Run(...) error = %v; wantErr %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}

			switch tc.name {
			case "string type", "trim string type":
				strVal, err := resolve.AsValue[*resolve.StringValue](got)
				if err != nil {
					t.Fatalf("expected StringValue: %v", err)
				}
				if strVal.RawGNString() != tc.wantString {
					t.Errorf("got %q, want %q", strVal.RawGNString(), tc.wantString)
				}
			case "list lines type":
				listVal, err := resolve.AsValue[*resolve.ListValue](got)
				if err != nil {
					t.Fatalf("expected ListValue: %v", err)
				}
				vals := listVal.Values()
				var gotLines []string
				for val := range vals {
					strVal, err := resolve.AsValue[*resolve.StringValue](val)
					if err != nil {
						t.Fatalf("expected StringValue in list: %v", err)
					}
					gotLines = append(gotLines, strVal.RawGNString())
				}
				wantLines := []string{"line1", "line2"} // trailing empty line is skipped in "list lines"
				if len(gotLines) != len(wantLines) {
					t.Fatalf("got list size %d, want %d", len(gotLines), len(wantLines))
				}
				for i := range wantLines {
					if gotLines[i] != wantLines[i] {
						t.Errorf("got line %d = %q, want %q", i, gotLines[i], wantLines[i])
					}
				}
			case "scope type":
				scopeVal, err := resolve.AsValue[*resolve.ScopeValue](got)
				if err != nil {
					t.Fatalf("expected ScopeValue: %v", err)
				}
				a := scopeVal.Scope().Value("a", false)
				if a == nil {
					t.Error("scope missing 'a'")
				} else {
					intVal, err := resolve.AsValue[*resolve.IntegerValue](a)
					if err != nil {
						t.Fatalf("expected IntegerValue for a: %v", err)
					}
					if intVal.Value() != 12 {
						t.Errorf("got a = %d, want 12", intVal.Value())
					}
				}
				b := scopeVal.Scope().Value("b", false)
				if b == nil {
					t.Error("scope missing 'b'")
				} else {
					strVal, err := resolve.AsValue[*resolve.StringValue](b)
					if err != nil {
						t.Fatalf("expected StringValue for b: %v", err)
					}
					if strVal.RawGNString() != "bar" {
						t.Errorf("got b = %q, want \"bar\"", strVal.RawGNString())
					}
				}
			case "value type":
				listVal, err := resolve.AsValue[*resolve.ListValue](got)
				if err != nil {
					t.Fatalf("expected ListValue: %v", err)
				}
				vals := listVal.Values()
				var gotInts []int64
				for val := range vals {
					intVal, err := resolve.AsValue[*resolve.IntegerValue](val)
					if err != nil {
						t.Fatalf("expected IntegerValue in list: %v", err)
					}
					gotInts = append(gotInts, intVal.Value())
				}
				wantInts := []int64{1, 2, 3}
				if len(gotInts) != len(wantInts) {
					t.Fatalf("got list size %d, want %d", len(gotInts), len(wantInts))
				}
				for i := range wantInts {
					if gotInts[i] != wantInts[i] {
						t.Errorf("got int %d = %d, want %d", i, gotInts[i], wantInts[i])
					}
				}
			}
		})
	}
}
