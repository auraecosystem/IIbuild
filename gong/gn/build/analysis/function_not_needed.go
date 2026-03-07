package analysis

import (
	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/resolve"
)

type notNeededFunction struct{}

func (notNeededFunction) HelpShort() string { return "not_needed: Stub." }
func (notNeededFunction) Help() string      { return "Stub for not_needed." }
func (notNeededFunction) IsTarget() bool    { return false }

func (notNeededFunction) Run(targetScope *resolve.Scope, call *parse.FunctionCallNode, args []resolve.Value) (resolve.Value, error) {
	if len(args) == 0 || len(args) > 3 {
		return nil, resolve.ArgumentCountError{
			OriginFunction: resolve.OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for not_needed.",
		}
	}

	argIndex := 0
	scope := targetScope

	// 1. Optional scope parameter
	if scopeValue, ok := args[argIndex].(*resolve.ScopeValue); ok {
		scope = scopeValue.Scope()
		argIndex++
		if argIndex >= len(args) {
			return nil, resolve.ArgumentCountError{
				OriginFunction: resolve.OriginFunction{Call: call},
				Msg:            "Wrong number of arguments for not_needed.",
			}
		}
	}

	// 2. Variable list or star
	isStar := false
	var toMark []string
	if strVal, ok := args[argIndex].(*resolve.StringValue); ok {
		if strVal.RawGNString() == "*" {

			isStar = true
		} else {
			return nil, resolve.TypeError{Value: args[argIndex], Msg: "String must be \"*\" for not_needed to mark all."}
		}
	} else if listVal, ok := args[argIndex].(*resolve.ListValue); ok {
		for v := range listVal.Values() {
			sv, err := resolve.AsValue[*resolve.StringValue](v)
			if err != nil {
				return nil, resolve.TypeError{Value: args[argIndex], Msg: "Needs a list of strings."}
			}
			toMark = append(toMark, sv.RawGNString())
		}
	} else {
		return nil, resolve.TypeError{Value: args[argIndex], Msg: "Needs a string or list of strings."}
	}
	argIndex++

	// 3. Optional exclusions list
	exclusions := make(map[string]bool)
	if argIndex < len(args) {
		if !isStar {
			return nil, resolve.TypeError{Value: args[argIndex], Msg: "Exclusions only supported with \"*\"."}
		}
		listVal, ok := args[argIndex].(*resolve.ListValue)
		if !ok {
			return nil, resolve.TypeError{Value: args[argIndex], Msg: "Needs a list of strings for exclusions."}
		}
		for v := range listVal.Values() {
			sv, err := resolve.AsValue[*resolve.StringValue](v)
			if err != nil {
				return nil, resolve.TypeError{Value: args[argIndex], Msg: "Needs a list of strings for exclusions."}
			}
			exclusions[sv.RawGNString()] = true
		}
	}

	if isStar {
		for ident := range scope.ValuesInCurrentScope() {
			if !exclusions[ident] {
				scope.Value(ident, true)
			}
		}
	} else {
		for _, ident := range toMark {
			scope.Value(ident, true)
		}
	}

	return nil, nil
}
