//go:build tools

// The genfbs tool generates FlatBuffers schema files (.fbs) from Go struct definitions.
package main

import (
	"fmt"
	"go/types"
	"os"
	"reflect"
	"strings"

	"golang.org/x/tools/go/packages"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: go run -tags tools . <package_path> <root struct>")
	}
	targetPackage := args[0]
	rootStruct := args[1]

	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
	}

	pkgs, err := packages.Load(cfg, targetPackage)
	if err != nil {
		return fmt.Errorf("failed to load package %s: %w", targetPackage, err)
	}

	if packages.PrintErrors(pkgs) > 0 {
		return fmt.Errorf("package %s contains errors", targetPackage)
	}

	if len(pkgs) == 0 {
		return fmt.Errorf("no packages found for %s", targetPackage)
	} else if len(pkgs) > 1 {
		return fmt.Errorf("multiple packages found for %s", targetPackage)
	}
	pkg := pkgs[0]

	if len(pkg.Errors) > 0 {
		return fmt.Errorf("Package contained %d errors", len(pkg.Errors))
	}

	obj := pkg.Types.Scope().Lookup(rootStruct)
	if obj == nil {
		return fmt.Errorf("%s does not exist in %s", rootStruct, targetPackage)
	}

	typ := obj.Type()
	if tn, ok := obj.(*types.TypeName); ok {
		typ = tn.Type()
		if named, ok := typ.(*types.Named); ok {
			if s, ok := named.Underlying().(*types.Struct); ok {
				return generateSchemaFromType(named, s)
			}
		}
	}
	return fmt.Errorf("%s was not a struct", rootStruct)
}

func generateSchemaFromType(named *types.Named, s *types.Struct) error {
	structName := named.Obj().Name()
	var sb strings.Builder

	fmt.Fprintf(&sb, "namespace %s;\n\n", strings.ReplaceAll(named.Obj().Pkg().Name(), "_", ""))
	fmt.Fprintf(&sb, "table %s {\n", structName)

	found := false
	for i := 0; i < s.NumFields(); i++ {
		field := s.Field(i)
		tag := reflect.StructTag(s.Tag(i))
		println(field.Name(), tag)

		fbTag, ok := tag.Lookup("fb")
		if !ok {
			continue
		}
		println(fbTag)
		if fbTag == "serialize" {
			fbType, err := goTypeToFBSTypeFromTypes(field.Type())
			if err != nil {
				return fmt.Errorf("field %s: %w", field.Name(), err)
			}
			fmt.Fprintf(&sb, "  %s:%s;\n", field.Name(), fbType)
			found = true
		}
	}

	fmt.Println(sb.String())
	if !found {
		return nil // No tagged fields, not an error
	}

	fmt.Fprintf(&sb, "}\n")
	// TODO: Write to file instead of stdout
	return nil
}

func goTypeToFBSTypeFromTypes(t types.Type) (string, error) {
	if basic, ok := t.(*types.Basic); ok {
		switch basic.Kind() {
		case types.Int8:
			return "int8", nil
		case types.Int16:
			return "int16", nil
		case types.Int32:
			return "int32", nil
		case types.Int64:
			return "int64", nil
		case types.Uint8:
			return "uint8", nil
		case types.Uint16:
			return "uint16", nil
		case types.Uint32:
			return "uint32", nil
		case types.Uint64:
			return "uint64", nil
		case types.Float32:
			return "float32", nil
		case types.Float64:
			return "float64", nil
		case types.Bool:
			return "bool", nil
		case types.String:
			return "string", nil
		default:
			return "", fmt.Errorf("unsupported basic type: %s", basic.Name())
		}
	}
	// TODO: Handle other types like slices of primitives, other structs, etc.
	return "", fmt.Errorf("unsupported type: %s", t.String())
}
