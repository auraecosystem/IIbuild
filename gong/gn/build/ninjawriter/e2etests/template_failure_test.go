package e2etests

import (
	"testing"
)

func TestTemplateDropsDeps(t *testing.T) {
	files := map[string]string{
		"build/BUILDCONFIG.gn": `
set_default_toolchain("//:default")
`,
		"BUILD.gn": `
toolchain("default") {
  tool("stamp") {
    command = "touch {{output}}"
    description = "STAMP {{output}}"
  }
}

template("my_template") {
  group(target_name) {
    forward_variables_from(invoker, ["deps"])
  }
}

my_template("template_target") {
  deps = [":leaf_target"]
}

group("leaf_target") {
}

group("gn_all") {
  deps = [":template_target"]
}
`,
	}

	wantNinja := map[string]string{
		"build.ninja": `
# TODO: ninja_required_version
# TODO: rule gn
# TODO: rule build.ninja.stamp
# TODO: rule build.ninja
subninja toolchain.ninja
build leaf_target: phony
build template_target: phony
build gn_all: phony
build $:leaf_target: phony
build $:template_target: phony
build $:gn_all: phony

build all: phony

default all
`,
	}

	// I'm intentionally testing if it outputs the correct ninja rules for the deps
	// runTest expects exact match of wanted ninja content. Let's see if runTest fails or succeeds, or if it errors out during graph resolution.
	runTest(t, files, wantNinja)
}
