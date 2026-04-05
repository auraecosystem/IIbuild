# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def __copy_handler(ctx, cmd):
    input = cmd.inputs[0]
    out = cmd.outputs[0]
    ctx.actions.copy(input, out, recursive = False)
    ctx.actions.exit(exit_status = 0)

__handlers = {
    "copy": __copy_handler,
}

def init(ctx):
    return module(
        "config",
        step_config = json.encode({
            "rules": [
                {
                    "name": "copy_rule",
                    "action": "copy_rule",
                    "handler": "copy",
                },
            ],
        }),
        filegroups = {},
        handlers = __handlers,
    )
