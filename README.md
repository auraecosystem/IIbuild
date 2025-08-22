# build.git repository

This repository contains tools developed and owned by the Chrome Build Team.

We're currently in the process of finalizing our migration from the
[infra/infra](https://source.chromium.org/chromium/infra/infra_superproject/+/main:infra/go/src/infra/build/)
repository. Please bear with us whilst we tidy up around here!

## Quick start

The steps for getting the code are:

1. [Install depot_tools](https://www.chromium.org/developers/how-tos/install-depot-tools)
2. Run `git clone https://chromium.googlesource.com/build`

### Working with rust

#### Getting rust-analyzer to work (cross-references)
```
{
    "rust-analyzer.workspace.discoverConfig": {
        "command": ["bazel/discover_rust_project.sh"],
        "progressLabel": "rust_analyzer",
        "filesToWatch": ["BUILD", "BUILD.bazel", "MODULE.bazel"]
    }
}
```

#### Writing code
Just use the standard bazel workflow. Prefer one file per target, similar to what you would do for C++, as that significantly improves rust's build performance.

#### Hooking up a debugger
1) Run `bazel build <target to debug>`. Bazel will print the path to the target.
2) Add a `launch.json` entry like so:
```
{
    "type": "lldb",
    "request": "launch",
    "name": "Run <target label>",
    "cwd": "${workspaceFolder}",
    "program": "${workspaceFolder}/<path printed by bazel>",
    "args": [],
    "sourceLanguages": [ "rust" ]
},
```

Optionally, you can also add a pre-task to run `bazel build`

#### Presubmits
To check formatting, linting, and testing, run `bazel test --bazelrc=bazel/ci.bazelrc //...`.

#### Updating third-party deps
Update `third_party/Cargo.toml`, then run `cargo update` in the `third_party` directory.

### Working with go
We use the standard Go module workflow to work on our projects.

## Links

- [Code Search](https://source.chromium.org/chromium/build)
