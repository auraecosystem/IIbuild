package rules

/*
gong has no concept of toolchains (other than syntactic sugar in labels).
However, it does need a special implementation of a rule for the tool / toolchain function.
This is purely because the tool / toolchain functions have a special syntax in GN. Specifically:
* They are the only thing to take in a scope as a parameter, which bazel would not support.
* They are the only thing that has targets inside targets
* They are the only thing with an unknown set of attributes.

For example:
toolchain("32") {
	tool("cc") {
		command = "gcc {{source}}"
		...
	}

	toolchain_args = {
		use_doom_melon = true  # Doom melon always required for 32-bit builds.
		current_cpu = "x86"
	}
}

*/

// In rules_toolchains, there is a many-many relationship between toolchains and args..
// For example, rules_toolchains supports something like
// "add -o {{output}}" for c_compile, cxx_compile, and cxx_module.
// In GN, however, there is a 1:1 relationship between tools and args, so we will combine them.
type Tool struct {
	tool ToolInfo
	args ArgsInfo
}

// This returns the providers used in rules_toolchains.
func tool(name string, command string) (Tool, error) {
	// Given the following tool
	// tool("cc") {
	// 	command = "gcc {{source}} -o {{output}}"
	// 	...
	// }
	// We would return something along the lines of:
	Tool{
		tool: ToolInfo{path: "gcc"},
		args: ArgsInfo{
			[FormattedArg{
				fmt: "%s -o %s",
				params: [VariableInfo("source"), VariableInfo("output")]}
			],
			actionType: ActionTypeInfo(mnemonic="Cc", name="cc")
		}
	}
}

func toolchain(tools []Tool, toolchainArgs *Scope, propogatesConfigs bool, deps []Label) (ToolchainInfo, error) {
  // Given the above example, we would return:
	ToolchainInfo{
		tool_map: {
			// map the cc action type to running with gcc
			tools.args.actionType: tools.tool for tool in tools
		}
		defaults_by_action: {
			// map the cc action type to the args we specified for said action type
			tools.args.actionType: tools.args for tool in tools
		}
	}
}