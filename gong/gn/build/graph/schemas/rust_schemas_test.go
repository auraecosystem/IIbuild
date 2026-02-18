package schemas

import (
	"errors"
	"fmt"
	"iter"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
)

func mustSourceFile(t *testing.T, path string) fs.SourceFile {
	t.Helper()
	f, err := fs.MakeSourceFile(path)
	if err != nil {
		t.Fatalf("failed to make source file %q: %v", path, err)
	}
	return f
}

func TestRustLibrarySchema_Resolver(t *testing.T) {
	type gotToolCall struct {
		Tool       string
		Source     fs.SourceFile
		Inputs     []fs.SourceFile
		OutputName string
	}
	cmpOpts := []cmp.Option{
		cmp.Comparer(func(x, y fs.SourceFile) bool {
			return x.Filename() == y.Filename()
		}),
	}

	for _, tc := range []struct {
		name      string
		ctx       graph.ResolverContext
		want      RustLibraryMetadata
		wantTools []gotToolCall
		wantErr   any
	}{
		{
			name: "simple",
			ctx: graph.ResolverContext{
				// TODO: better to have helper to construct fake ResolverContext
				// based on provided target vars?
				StringFor: func(varName string) (string, error) {
					switch varName {
					case "name":
						return "my_rust_crate", nil
					default:
						return "", fmt.Errorf("unknown var %q", varName)
					}
				},
				SourceFileFor: func(varName string) (fs.SourceFile, error) {
					return fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)
				},
				SourceFilesFor: func(varName string) iter.Seq2[fs.SourceFile, error] {
					return func(yield func(fs.SourceFile, error) bool) {
						switch varName {
						case "sources":
							if !yield(mustSourceFile(t, "//src/lib.rs"), nil) {
								return
							}
						default:
							if !yield(fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)) {
								return
							}
						}
					}
				},
				ResolvedTargetsFor: func(varName string) iter.Seq2[graph.Resolution, error] {
					return func(yield func(graph.Resolution, error) bool) {}
				},
			},
			want: RustLibraryMetadata{
				CrateName:  "my_rust_crate",
				OutputRlib: mustSourceFile(t, "//out/obj/libmy_rust_crate.rlib"),
			},
			wantTools: []gotToolCall{
				{
					Tool:       "rust_rlib",
					Source:     mustSourceFile(t, "//src/lib.rs"),
					Inputs:     []fs.SourceFile{mustSourceFile(t, "//src/lib.rs")},
					OutputName: "libmy_rust_crate.rlib",
				},
			},
		},
		{
			name: "multi",
			ctx: graph.ResolverContext{
				// TODO: better to have helper to construct fake ResolverContext
				// based on provided target vars?
				StringFor: func(varName string) (string, error) {
					switch varName {
					case "name":
						return "my_rust_crate", nil
					default:
						return "", fmt.Errorf("unknown var %q", varName)
					}
				},
				SourceFileFor: func(varName string) (fs.SourceFile, error) {
					switch varName {
					case "crate_root":
						return mustSourceFile(t, "//src/custom_root.rs"), nil
					default:
						return fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)
					}
				},
				SourceFilesFor: func(varName string) iter.Seq2[fs.SourceFile, error] {
					return func(yield func(fs.SourceFile, error) bool) {
						switch varName {
						case "sources":
							if !yield(mustSourceFile(t, "//src/custom_root.rs"), nil) {
								return
							}
							if !yield(mustSourceFile(t, "//src/other_file.rs"), nil) {
								return
							}
						default:
							if !yield(fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)) {
								return
							}
						}
					}
				},
				ResolvedTargetsFor: func(varName string) iter.Seq2[graph.Resolution, error] {
					return func(yield func(graph.Resolution, error) bool) {}
				},
			},
			want: RustLibraryMetadata{
				CrateName:  "my_rust_crate",
				OutputRlib: mustSourceFile(t, "//out/obj/libmy_rust_crate.rlib"),
			},
			wantTools: []gotToolCall{
				{
					Tool:   "rust_rlib",
					Source: mustSourceFile(t, "//src/custom_root.rs"),
					Inputs: []fs.SourceFile{
						mustSourceFile(t, "//src/custom_root.rs"),
						mustSourceFile(t, "//src/other_file.rs"),
					},
					OutputName: "libmy_rust_crate.rlib",
				},
			},
		},
		{
			name: "transitivedep",
			ctx: graph.ResolverContext{
				// TODO: better to have helper to construct fake ResolverContext
				// based on provided target vars?
				StringFor: func(varName string) (string, error) {
					switch varName {
					case "name":
						return "foo", nil
					default:
						return "", fmt.Errorf("unknown var %q", varName)
					}
				},
				SourceFileFor: func(varName string) (fs.SourceFile, error) {
					return fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)
				},
				SourceFilesFor: func(varName string) iter.Seq2[fs.SourceFile, error] {
					return func(yield func(fs.SourceFile, error) bool) {
						switch varName {
						case "sources":
							if !yield(mustSourceFile(t, "//src/lib.rs"), nil) {
								return
							}
						default:
							if !yield(fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)) {
								return
							}
						}
					}
				},
				ResolvedTargetsFor: func(varName string) iter.Seq2[graph.Resolution, error] {
					return func(yield func(graph.Resolution, error) bool) {
						switch varName {
						case "deps":
							yield(graph.Resolution{
								Metadata: RustLibraryMetadata{
									OutputRlib: mustSourceFile(t, "//out/obj/bar.rlib"),
									TransitiveRlibs: []fs.SourceFile{
										mustSourceFile(t, "//out/obj/baz.rlib"),
									},
								},
							}, nil)
						default:
							if !yield(graph.Resolution{}, fmt.Errorf("unknown var %q", varName)) {
								return
							}
						}
					}
				},
			},
			want: RustLibraryMetadata{
				CrateName:  "foo",
				OutputRlib: mustSourceFile(t, "//out/obj/libfoo.rlib"),
				TransitiveRlibs: []fs.SourceFile{
					mustSourceFile(t, "//out/obj/bar.rlib"),
					mustSourceFile(t, "//out/obj/baz.rlib"),
				},
			},
			wantTools: []gotToolCall{
				// build libfoo.rlib: rust_rlib lib.rs | lib.rs obj/libbar.rlib obj/libbaz.rlib
				{
					Tool:   "rust_rlib",
					Source: mustSourceFile(t, "//src/lib.rs"),
					Inputs: []fs.SourceFile{
						mustSourceFile(t, "//src/lib.rs"),
						mustSourceFile(t, "//out/obj/bar.rlib"),
						mustSourceFile(t, "//out/obj/baz.rlib"),
					},
					OutputName: "libfoo.rlib",
				},
			},
		},
		{
			name: "badcrateroot",
			ctx: graph.ResolverContext{
				// TODO: better to have helper to construct fake ResolverContext
				// based on provided target vars?
				StringFor: func(varName string) (string, error) {
					switch varName {
					case "name":
						return "bad_crate", nil
					default:
						return "", fmt.Errorf("unknown var %q", varName)
					}
				},
				SourceFileFor: func(varName string) (fs.SourceFile, error) {
					return fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)
				},
				SourceFilesFor: func(varName string) iter.Seq2[fs.SourceFile, error] {
					return func(yield func(fs.SourceFile, error) bool) {
						switch varName {
						case "sources":
							// Yields two sources but none called "lib.rs".
							if !yield(mustSourceFile(t, "//src/a.rs"), nil) {
								return
							}
							if !yield(mustSourceFile(t, "//src/b.rs"), nil) {
								return
							}
						default:
							if !yield(fs.SourceFile{}, fmt.Errorf("unknown var %q", varName)) {
								return
							}
						}
					}
				},
			},
			wantErr: &CrateRootNotFoundError{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotTools []gotToolCall
			tc.ctx.DeclareTool = func(tool string, source fs.SourceFile, inputs []fs.SourceFile, outputName string) (fs.SourceFile, error) {
				gotTools = append(gotTools, gotToolCall{
					Tool:       tool,
					Source:     source,
					Inputs:     inputs,
					OutputName: outputName,
				})
				return mustSourceFile(t, "//out/obj/"+outputName), nil
			}
			got, err := RustLibrarySchema.Resolver(tc.ctx)

			wantErr := tc.wantErr != nil
			gotErr := err != nil

			if gotErr != wantErr {
				t.Fatalf("Resolver() got err=%v (%T), wantErr %T", err, err, tc.wantErr)
			}

			if gotErr {
				if !errors.As(err, tc.wantErr) {
					t.Errorf("Resolver() got err=%v (%T), wantErr %T", err, err, tc.wantErr)
				}
				return
			}

			if diff := cmp.Diff(tc.want, got, cmpOpts...); diff != "" {
				t.Errorf("Resolver(); diff (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tc.wantTools, gotTools, cmpOpts...); diff != "" {
				t.Errorf("Resolver() DeclareTool calls mismatch; diff (-want +got):\n%s", diff)
			}
		})
	}
}
