package analysis

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/build/fs"
	"go.chromium.org/build/gong/gn/build/graph"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/syntax"
)

func mustDir(t *testing.T, path string) fs.SourceDir {
	t.Helper()
	d, err := fs.MakeSourceDir(path)
	if err != nil {
		t.Fatalf("failed to make source dir %q: %v", path, err)
	}
	return d
}

func TestBuilder_RecordDefinedItem_CreatesRecordsForDeps(t *testing.T) {
	targetLabel := environment.Label{Dir: mustDir(t, "//"), Name: "main_target"}
	dep1Label := environment.Label{Dir: mustDir(t, "//bar"), Name: "baz"}
	dep2Label := environment.Label{Dir: mustDir(t, "//bar"), Name: "qux"}
	toolchainLabel := environment.Label{Dir: mustDir(t, "//build"), Name: "tc"}
	dep1Origin := &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenString, "//bar:baz")}
	dep2Origin := &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenString, "//bar:qux")}
	target := &graph.Target{
		ItemInfo: graph.ItemInfo{
			label:       targetLabel,
			definedFrom: &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "main_target")},
		},
		Schema: &graph.ExecutableSchema,
		Values: map[string]graph.ProcessedValue{
			"name": graph.StringValue{str: "main_target"},
			"deps": graph.LabelListValue{List: []environment.LabelWithOrigin{
				{
					Label:  dep1Label,
					Origin: dep1Origin,
				},
				{
					Label:  dep2Label,
					Origin: dep2Origin,
				},
			}},
		},
	}
	wantUnresolved := []environment.LabelWithOrigin{
		{
			Label:  dep1Label,
			Origin: dep1Origin,
		},
		{
			Label:  dep2Label,
			Origin: dep2Origin,
		},
		{
			Label:  toolchainLabel,
			Origin: target.DefinedFrom(),
		},
	}

	builder := MakeBuilder(nil)
	unresolvedDeps, err := builder.RecordDefinedItem(target)
	if err != nil {
		t.Fatalf("RecordDefinedItem(_)=_, %v; want nil err", err)
	}

	if diff := cmp.Diff(wantUnresolved, unresolvedDeps); diff != "" {
		t.Errorf("RecordDefinedItem(_); diff (-want +got):\n%s", diff)
	}
	targetRec, ok := builder.records[targetLabel]
	if !ok {
		t.Fatal("no record for //:main_target created")
	}
	if targetRec.item != target {
		t.Errorf("record //:main_target %v; want %v", targetRec.item, target)
	}
	dep1Rec, ok := builder.records[dep1Label]
	if !ok {
		t.Error("no record for //bar:baz created")
	} else if dep1Rec.state != itemStateUndefined {
		t.Errorf("record //bar:baz state=%v; want itemStateUndefined as Target not seen", dep1Rec.state)
	}
	dep2Rec, ok := builder.records[dep2Label]
	if !ok {
		t.Error("no record for //bar:qux created")
	} else if dep2Rec.state != itemStateUndefined {
		t.Errorf("record //bar:qux state=%v; want itemStateUndefined as Target not seen", dep2Rec.state)
	}
	if _, isDep := targetRec.dependencies[dep1Rec]; !isDep {
		t.Error("record //:main_target missing edge to //bar:baz")
	}
	if _, isDep := targetRec.dependencies[dep2Rec]; !isDep {
		t.Error("record //:main_target missing edge to //bar:qux")
	}
	if targetRec.unresolvedDeps != 3 {
		t.Errorf("record //:main_target unresolvedDeps=%d; want 3", targetRec.unresolvedDeps)
	}
}

func TestBuilder_ItemTypeMismatch(t *testing.T) {
	configLabel := environment.Label{Dir: mustDir(t, "//"), Name: "foo_config"}
	targetLabel := environment.Label{Dir: mustDir(t, "//"), Name: "foo_target"}
	depLabel := environment.Label{Dir: mustDir(t, "//bar"), Name: "baz_target"}
	cfgItem := &graph.Config{
		ItemInfo: graph.ItemInfo{
			label:       configLabel,
			definedFrom: &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "foo_config")},
		},
	}
	depItem := &graph.Target{
		ItemInfo: graph.ItemInfo{
			label:       depLabel,
			definedFrom: &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "baz_target")},
		},
		Schema: &graph.SharedLibrarySchema,
		Values: map[string]graph.ProcessedValue{
			"name": graph.StringValue{str: "baz_target"},
		},
	}

	for _, tc := range []struct {
		name         string
		targetValues map[string]graph.ProcessedValue
	}{
		{
			name: "configindeps",
			targetValues: map[string]graph.ProcessedValue{
				"deps": graph.LabelListValue{List: []environment.LabelWithOrigin{
					{Label: configLabel, Origin: cfgItem.DefinedFrom()},
				}},
			},
		},
		{
			name: "targetinconfigs",
			targetValues: map[string]graph.ProcessedValue{
				"configs": graph.LabelListValue{List: []environment.LabelWithOrigin{
					{Label: depLabel, Origin: depItem.DefinedFrom()},
				}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builder := MakeBuilder(nil)
			if _, err := builder.RecordDefinedItem(cfgItem); err != nil {
				t.Fatalf("Failed to define config: %v", err)
			}
			if _, err := builder.RecordDefinedItem(depItem); err != nil {
				t.Fatalf("Failed to define config: %v", err)
			}
			_, err := builder.RecordDefinedItem(&graph.Target{
				ItemInfo: graph.ItemInfo{
					label:       targetLabel,
					definedFrom: &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "foo_target")},
				},
				Schema: &graph.ExecutableSchema,
				Values: tc.targetValues,
			})

			if err == nil {
				t.Errorf("RecordDefinedItem(_)=_, ok; want err")
			}
			var typeErr ItemTypeMismatchError
			if !errors.As(err, &typeErr) {
				t.Errorf("RecordDefinedItem(_)=_, err type %T; want %T", err, typeErr)
			}
		})
	}
}
