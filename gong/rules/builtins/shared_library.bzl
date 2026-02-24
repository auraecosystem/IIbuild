load("@rules_toolchains//toolchains:generic_rule.bzl", "GENERIC_RULE_ATTRS", "run_action")
load("@rules_toolchains//toolchains:toolchain_info.bzl", "ActionTypeInfo")

def _shared_library_impl(ctx):
  toolchain = ctx.attr.toolchain.config

  output = ctx.actions.declare_file(ctx.label.name + ".o")

  sources = depset(transitive = [src.files for src in ctx.attr.sources])
  shared_libraries = [dep[LangInfo].compiled for dep in ctx.attr.deps]
  sources = depset(transitive = [src.files for src in ctx.attr.sources] + [dep[CcInfo].public for dep in ctx.attr.deps])

  variables = struct(
    output = output,
    source_files = source_files.to_list(),
    shared_libraries = shared_libraries,
    cflags_cc = [...]
  )
  # run_action calls ctx.actions.run under the hood
  run_action(
    ctx,
    toolchain_config = toolchain,
    action_type = ctx.attr._compile_action[ActionTypeInfo],
    variables = variables,
  )
  return LangInfo(
    compiled = output,
    transitive_deps = depset([output], transitive = [dep[LangInfo].transitive_deps for dep in ctx.attr.deps]),
  )

shared_library = rule(
  implementation = _static_library_impl
  attrs = {
    "_compile_action": attr.label(default = "//builtins/actions:compile_action", providers = [ActionInfo])
    "_toolchain": attr.label(default = "//builtins:current_toolchain", providers = [ToolchainInfo]),
    "sources": attr.label_list(allow_files=True),
    "public": attr.label_list(allow_files=True),
    "deps": attr.label_list(providers = [CcInfo]),
    "public_deps": attr.label_list(providers = [CcInfo]),
  }
)