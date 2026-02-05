# Copyright 2026 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.

load("@builtin//path.star", "path")
load("@builtin//encoding.star", "json")
load("@builtin//struct.star", "module")

def __cxx(ctx, cmd):
    ctx.actions.fix(
        auxiliary_log_output_files = [
            path.join(cmd.dir, "aux.out"),
            path.join(cmd.dir, "aux_missing.out"),
        ],
        auxiliary_log_output_dirs = [
            path.join(cmd.dir, "aux_dir"),
            path.join(cmd.dir, "aux_missing_dir"),
        ],
    )

def init(ctx):
    step_config = {
        "platforms": {
            "default": {
                "OSFamily": "Linux",
            },
        },
        "rules": [
            {
                "name": "cxx",
                "action": "cxx",
                "handler": "__cxx",
                "remote": True,
                "platform_ref": "default",
            },
        ],
    }
    return module(
        "config",
        reproxy_config = {
            "platform": {
                "OSFamily": "Linux",
            },
        },
        step_config = json.encode(step_config),
        filegroups = {},
        handlers = {
            "__cxx": __cxx,
        },
    )
