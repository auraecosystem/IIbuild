package analysis

import (
	"testing"

	"go.chromium.org/build/gong/gn/build/environment"
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/syntax"
)

func TestBuilder_RecordDefinedItem_CreatesRecordsForDeps(t *testing.T) {
	targetLabel := environment.Label{Dir: mustDir(t, "//"), Name: "main_target"}
	dep1Label := environment.Label{Dir: mustDir(t, "//"), Name: "dep_one"}
	dep2Label := environment.Label{Dir: mustDir(t, "//"), Name: "dep_two"}
	target := &Target{
		itemInfo: itemInfo{
			label:       targetLabel,
			definedFrom: &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenIdentifier, "main_target")},
		},
		targetType: "executable",
		privateDeps: []LabelTargetPair{
			{
				Label:  dep1Label,
				Origin: &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenString, ":dep_one")},
			},
			{
				Label:  dep2Label,
				Origin: &parse.IdentifierNode{Value: syntax.MakeToken(syntax.TokenString, ":dep_two")},
			},
		},
	}

	builder := MakeBuilder(nil)
	if err := builder.RecordDefinedItem(target); err != nil {
		t.Fatalf("RecordDefinedItem %v; want nil err", err)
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
		t.Error("no record for //:dep_one created")
	} else if dep1Rec.item != nil {
		t.Errorf("record //:dep_one item=%v; want nil since Target not seen", dep1Rec.item)
	}
	dep2Rec, ok := builder.records[dep2Label]
	if !ok {
		t.Error("no record for //:dep_two created")
	} else if dep2Rec.item != nil {
		t.Errorf("record //:dep_two item=%v; want nil since Target not seen", dep2Rec.item)
	}
	if _, isDep := targetRec.dependencies[dep1Rec]; !isDep {
		t.Error("record //:main_target missing edge to //:dep_one")
	}
	if _, isDep := targetRec.dependencies[dep2Rec]; !isDep {
		t.Error("record //:main_target missing edge to //:dep_two")
	}
	if targetRec.unresolvedDeps != 2 {
		t.Errorf("record //:main_target unresolvedDeps=%d; want 2", targetRec.unresolvedDeps)
	}
}
