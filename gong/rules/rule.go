package rules

type Attribute struct {
	mandatory bool
	doc string 
	// If no value is provided and the field is not mandatory, create will be passed this value.
	defaultValue starlark.Value
	// When a rule is instantiated into a target, this function is called on the value of the attribute passed to a rule.
	// This function validates that the value is allowed and converts it to the appropriate type.
	//
	// For example, if I write `rule(attrs = {"deps": attr.label_list(providers = [CcInfo])})``
	// then when I write `my_rule(deps = ["//foo"])`
	// this function is called with `["//foo"]` and will return `[<Target for //foo>]`
	// If I write instead `my_rule(deps = "//foo")`, it would fail validation and return a type error.
	create func(value starlark.Value) (starlark.Value, error)
}

// https://bazel.build/rules/lib/globals/bzl.html#rule
type Rule struct {
	impl func(Ctx) []Provider
	attribuctes map[string]attribute
}
