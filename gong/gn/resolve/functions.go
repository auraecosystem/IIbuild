// Copyright 2025 The Chromium Authors
// Use of this source code is governed by a BSD-style license that can be
// found in the LICENSE file.

package resolve

import (
	"errors"
	"fmt"

	"go.chromium.org/build/gong/gn/parse"
	"go.chromium.org/build/gong/gn/syntax"
	"go.chromium.org/build/gong/ui"
)

// FunctionInfo represents common metadata for a function.
type FunctionInfo interface {
	// HelpShort returns a short help string.
	HelpShort() string
	// Help returns an extended help string.
	Help() string
	// IsTarget returns whether this function represents a target.
	IsTarget() bool
}

// BlockFunctionInfo represents a function that takes arguments and a block and returns a Value.
// The Run function may assume that block is never nil.
type BlockFunctionInfo interface {
	FunctionInfo
	// Run executes the function.
	Run(scope *Scope, call *parse.FunctionCallNode, args []Value, block *parse.BlockNode) (Value, error)
}

// SimpleFunctionInfo represents a simple function that only takes arguments and returns a Value.
type SimpleFunctionInfo interface {
	FunctionInfo
	// Run executes the function.
	Run(scope *Scope, call *parse.FunctionCallNode, args []Value) (Value, error)
}

// NodeFunctionInfo represents a function that takes the raw AST node.
// This is used for built-in functions like defined() that need their arguments unevaluated.
type NodeFunctionInfo interface {
	FunctionInfo
	// RunNode executes the function given the raw function call node.
	RunNode(scope *Scope, call *parse.FunctionCallNode) (Value, error)
}

// EnsureSingleStringArg is a helper to check for a single string arg,
// and standardize the error message if this isn't the case.
func EnsureSingleStringArg(function *parse.FunctionCallNode, args []Value) (*StringValue, error) {
	if len(args) != 1 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{Call: function},
			Msg:            "Incorrect arguments.",
			Help:           "This function requires a single string argument.",
		}
	}
	return AsValue[*StringValue](args[0])
}

// AssertFunction is a function that asserts an expression is true.
type AssertFunction struct{}

func (AssertFunction) HelpShort() string {
	return "assert: Assert an expression is true at generation time."
}
func (AssertFunction) Help() string {
	return `assert(<condition> [, <error string>])

  If the condition is false, the build will fail with an error. If the
  optional second argument is provided, that string will be printed
  with the error message.`
}
func (AssertFunction) IsTarget() bool { return false }
func (AssertFunction) Run(scope *Scope, call *parse.FunctionCallNode, args []Value) (Value, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{call},
			Msg:            "Wrong number of arguments for assert.",
			Help:           "assert() takes one or two arguments, were you expecting something else?",
		}
	}

	assertValue, err := AsValue[*BooleanValue](args[0])
	if err != nil {
		return nil, TypeError{
			Value: args[0],
			Msg:   "Assertion value not a bool.",
		}
	}
	assertMessage := ""
	if len(args) == 2 {
		assertMessageValue, err := AsValue[*StringValue](args[1])
		if err != nil {
			return nil, TypeError{
				Value: args[1],
				Msg:   "Assertion message is not a string.",
			}
		}
		assertMessage = assertMessageValue.value
	}

	if !assertValue.value {
		// TODO: use args[0].origin to add extra hint "this is where it was set"
		return nil, AssertError{
			OriginFunction: OriginFunction{Call: call},
			Details:        assertMessage,
		}
	}
	return nil, nil
}

// DefinedFunction is a function that checks if an identifier is defined.
type DefinedFunction struct{}

func (DefinedFunction) HelpShort() string {
	return "defined: Returns whether an identifier is defined."
}
func (DefinedFunction) Help() string {
	return "defined(foo)\n\n  Returns true if the given identifier is defined."
}
func (DefinedFunction) IsTarget() bool { return false }
func (DefinedFunction) RunNode(scope *Scope, call *parse.FunctionCallNode) (Value, error) {
	if call.Args == nil || len(call.Args.Contents) != 1 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for defined.",
			Help:           "defined() takes exactly one argument.",
		}
	}

	arg := call.Args.Contents[0]
	switch n := arg.(type) {
	case *parse.IdentifierNode:
		val := scope.Value(n.Value.Value(), true)
		return &BooleanValue{origin: call, value: val != nil}, nil
	case *parse.AccessorNode:
		if n.Member != nil {
			baseVal := scope.Value(n.Base.Value(), true)
			if baseVal != nil {
				if scopeVal, ok := baseVal.(*ScopeValue); ok {
					return &BooleanValue{origin: call, value: scopeVal.scope.Value(n.Member.Value.Value(), true) != nil}, nil
				}
			}
		} else if n.Subscript != nil {
			baseValue := scope.Value(n.Base.Value(), true)
			if baseValue == nil {
				return &BooleanValue{origin: call, value: false}, nil
			}
			
			subscriptVal, err := ExecuteNode(n.Subscript, scope)
			if subscriptVal == nil {
				return nil, err
			}

			switch baseValue.valueType() {
			case ValueTypeList:
				listValue := baseValue.(*ListValue)
				intVal, ok := subscriptVal.(*IntegerValue)
				if !ok {
					return nil, TypeError{
						Value: subscriptVal,
						Msg:   fmt.Sprintf("List subscript must be an integer, got %s.", subscriptVal.valueType()),
					}
				}
				
				i := int(intVal.value)
				sz := len(listValue.list)
				if sz == 0 {
					return &BooleanValue{origin: call, value: false}, nil
				}
				if i < 0 {
					i += sz
				}
				inBounds := i >= 0 && i < sz
				return &BooleanValue{origin: call, value: inBounds}, nil

			case ValueTypeScope:
				stringValue, ok := subscriptVal.(*StringValue)
				if !ok {
					return nil, TypeError{
						Value: subscriptVal,
						Msg:   fmt.Sprintf("Scope subscript must be a string, got %s.", subscriptVal.valueType()),
					}
				}
				
				scopeValue := baseValue.(*ScopeValue)
				exists := scopeValue.scope.Value(stringValue.value, true) != nil
				return &BooleanValue{origin: call, value: exists}, nil
				
			default:
				return nil, TypeError{
					Value:            baseValue,
					Msg:              fmt.Sprintf("Expecting either a list or a scope for subscript, got %s.", baseValue.valueType()),
					locationOverride: n.Base.Range().Begin(),
					rangesOverride:   []syntax.LocationRange{n.Base.Range()},
				}
			}
		}
		return &BooleanValue{origin: call, value: false}, nil
	default:
		return nil, ASTError{
			OriginNode: parse.OriginNode{Node: arg},
			details:    "Argument to defined() must be an identifier or accessor.",
		}
	}
}

// ForeachFunction is a function that iterates over a list.
type ForeachFunction struct{}

func (ForeachFunction) HelpShort() string {
	return "foreach: Iterate over a list."
}
func (ForeachFunction) Help() string {
	return "foreach(<loop_var>, <list>) {\n  <loop contents>\n}"
}
func (ForeachFunction) IsTarget() bool { return false }
func (ForeachFunction) RunNode(scope *Scope, call *parse.FunctionCallNode) (Value, error) {
	if call.Args == nil || len(call.Args.Contents) != 2 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for foreach.",
			Help:           "foreach() takes exactly two arguments.",
		}
	}
	if call.Block == nil {
		return nil, TypeError{
			Msg:              "This function call requires a block.",
			Help:             "foreach(a, b) { ... }",
			locationOverride: call.Function.Range().Begin(),
			rangesOverride:   []syntax.LocationRange{call.Function.Range()},
		}
	}

	loopVarNode, ok := call.Args.Contents[0].(*parse.IdentifierNode)
	if !ok {
		return nil, TypeError{
			Msg:              "First argument to foreach must be an identifier.",
			locationOverride: call.Args.Contents[0].LocationRange().Begin(),
			rangesOverride:   []syntax.LocationRange{call.Args.Contents[0].LocationRange()},
		}
	}
	loopVarName := loopVarNode.Value.Value()

	listNodeValue, err := ExecuteNode(call.Args.Contents[1], scope)
	if err != nil {
		return nil, err
	}
	listValue, err := AsValue[*ListValue](listNodeValue)
	if err != nil {
		return nil, err
	}

	oldRecord, hasOld := scope.values[loopVarName]

	for _, item := range listValue.list {
		scope.SetValue(loopVarName, item, loopVarNode)
		_, err := ExecuteNode(call.Block, scope)
		if err != nil {
			return nil, err
		}
	}

	if hasOld {
		scope.values[loopVarName] = oldRecord
	} else {
		delete(scope.values, loopVarName)
	}

	return nil, nil
}

// assertFailureFunction is an internal function for testing that checks a block fails with the given error message.
type assertFailureFunction struct{}

func (assertFailureFunction) HelpShort() string { return "assert_failure: Internal function." }
func (assertFailureFunction) Help() string {
	return `assert_failure(<error string> [, <help string>]) {
  <block that should fail>
}

  Executes the provided block, expecting it to fail with the provided
  error string. If the optional help string is specified, also checks
  that the help string matches.

  Only GN errors are expected. Any other Go error type is treated as an
  internal failure.

Examples

  assert_failure("Assertion failed.") {
	assert(false)
  }

  assert_failure("Negative array subscript.", "You gave me -1") {
    a = b[-1]
  }
`
}
func (assertFailureFunction) IsTarget() bool { return false }
func (assertFailureFunction) Run(scope *Scope, call *parse.FunctionCallNode, args []Value, block *parse.BlockNode) (Value, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{Call: call},
			Msg:            "Wrong number of arguments for assert_failure.",
			Help:           fmt.Sprintf("assert_failure() takes one or two arguments, but %d were given.", len(args))}
	}

	_, err := ExecuteNode(block, scope)
	var gnErr ui.PresentableError
	if errors.As(err, &gnErr) {
		assertMessageValue, err := AsValue[*StringValue](args[0])
		if err != nil {
			return nil, TypeError{
				Value: args[0],
				Msg:   "Assertion message is not a string.",
			}
		}
		assertMessage := assertMessageValue.value
		if gnErr.Message() != assertMessage {
			return nil, AssertError{
				OriginFunction: OriginFunction{Call: call},
				Details:        fmt.Sprintf("Wanted %q, got %q", assertMessage, gnErr.Message()),
			}
		}

		if len(args) == 2 {
			helpMessageValue, err := AsValue[*StringValue](args[1])
			if err != nil {
				return nil, TypeError{
					Value: args[1],
					Msg:   "Help message is not a string.",
				}
			}
			helpMessage := helpMessageValue.value
			if gnErr.HelpText() != helpMessage {
				return nil, AssertError{
					OriginFunction: OriginFunction{Call: call},
					Details:        fmt.Sprintf("Wanted %q, got %q", helpMessage, gnErr.HelpText()),
				}
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, AssertError{
			OriginFunction: OriginFunction{Call: call},
			Details:        fmt.Sprintf("Non-GN error encountered during execution of this block: %v", err),
		}
	}
	return nil, AssertError{
		OriginFunction: OriginFunction{Call: call},
		Details:        "Block did not fail.",
	}
}

// mockFunction is a mock implementation of FunctionInfo for testing.
type mockFunction struct {
	value int64
}

func (mockFunction) HelpShort() string { return "mock function" }
func (mockFunction) Help() string      { return "A mock function for testing that adds 42 to input." }
func (mockFunction) IsTarget() bool    { return false }
func (f *mockFunction) Run(scope *Scope, call *parse.FunctionCallNode, args []Value) (Value, error) {
	if len(args) != 1 {
		return nil, ArgumentCountError{
			OriginFunction: OriginFunction{Call: call},
			Msg:            "Expected 1 argument",
		}
	}
	intVal, ok := args[0].(*IntegerValue)
	if !ok {
		return nil, TypeError{
			Value: args[0],
			Msg:   "Expected an integer",
			Help:  "Please provide an integer argument",
		}
	}
	return &IntegerValue{value: intVal.value + 42, origin: call}, nil
}
