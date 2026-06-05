import argparse
import os
import re
import subprocess
import sys

# Copying helper functions from compare_ninja.py
def find_unescaped_colon(s):
    i = 0
    while i < len(s):
        if s[i] == '$':
            i += 2 # skip escape and escaped char
        elif s[i] == ':':
            return i
        else:
            i += 1
    return -1

def unescape_ninja_path(p):
    res = []
    i = 0
    while i < len(p):
        if p[i] == '$':
            if i + 1 < len(p):
                res.append(p[i+1])
                i += 2
            else:
                res.append('$')
                i += 1
        else:
            res.append(p[i])
            i += 1
    return "".join(res)

def split_escaped_spaces(s):
    paths = []
    curr = []
    i = 0
    while i < len(s):
        if s[i] == '$' and i + 1 < len(s) and s[i+1] == ' ':
            curr.append(' ')
            i += 2
        elif s[i] == ' ':
            if curr:
                paths.append("".join(curr))
                curr = []
            i += 1
        else:
            curr.append(s[i])
            i += 1
    if curr:
        paths.append("".join(curr))
    return paths

class NinjaParser:
    def __init__(self, base_dir):
        self.base_dir = base_dir
        self.edges = {} # output -> {rule, inputs, implicit, order_only, vars, file, env}
        self.rules = {}
        
    def parse(self, filepath, current_vars=None):
        if current_vars is None:
            current_vars = {}
            
        abs_path = os.path.join(self.base_dir, filepath)
        if not os.path.exists(abs_path):
            return
            
        with open(abs_path, "r") as f:
            lines = f.readlines()
            
        i = 0
        n = len(lines)
        while i < n:
            line = lines[i].strip()
            if not line or line.startswith("#"):
                i += 1
                continue
                
            while line.endswith("$") and i + 1 < n:
                line = line[:-1] + lines[i+1].strip()
                i += 1
                
            if line.startswith("rule "):
                rule_name = line.split()[1]
                rule_vars = {}
                i += 1
                while i < n and (lines[i].startswith("  ") or not lines[i].strip()):
                    rline = lines[i].strip()
                    if rline and not rline.startswith("#"):
                        parts = rline.split("=", 1)
                        if len(parts) == 2:
                            rule_vars[parts[0].strip()] = parts[1].strip()
                    i += 1
                self.rules[rule_name] = rule_vars
                continue
                
            if line.startswith("subninja "):
                sub_path = line.split(None, 1)[1].strip()
                # subninja defines a new scope, so we copy current_vars
                self.parse(unescape_ninja_path(sub_path), current_vars.copy())
                i += 1
                continue
                
            if line.startswith("include "):
                inc_path = line.split(None, 1)[1].strip()
                # include shares the current scope, so we pass it directly
                self.parse(unescape_ninja_path(inc_path), current_vars)
                i += 1
                continue
                
            if line.startswith("build "):
                colon_idx = find_unescaped_colon(line)
                if colon_idx == -1:
                    i += 1
                    continue
                    
                left = line[6:colon_idx].strip()
                right = line[colon_idx+1:].strip()
                
                outputs = [unescape_ninja_path(o) for o in split_escaped_spaces(left)]
                
                oo_parts = right.split("||", 1)
                order_only_str = oo_parts[1].strip() if len(oo_parts) == 2 else ""
                
                imp_parts = oo_parts[0].split("|", 1)
                implicit_str = imp_parts[1].strip() if len(imp_parts) == 2 else ""
                
                rule_and_inputs = split_escaped_spaces(imp_parts[0].strip())
                if not rule_and_inputs:
                    i += 1
                    continue
                rule_name = rule_and_inputs[0]
                inputs = [unescape_ninja_path(x) for x in rule_and_inputs[1:]]
                
                implicit = [unescape_ninja_path(x) for x in split_escaped_spaces(implicit_str)]
                order_only = [unescape_ninja_path(x) for x in split_escaped_spaces(order_only_str)]
                
                local_vars = {}
                i += 1
                while i < n and (lines[i].startswith("  ") or not lines[i].strip()):
                    lline = lines[i].strip()
                    if lline and not lline.startswith("#"):
                        vparts = lline.split("=", 1)
                        if len(vparts) == 2:
                            local_vars[vparts[0].strip()] = vparts[1].strip()
                    i += 1
                
                edge = {
                    "rule": rule_name,
                    "inputs": inputs,
                    "implicit": implicit,
                    "order_only": order_only,
                    "vars": local_vars,
                    "file": filepath,
                    "env": current_vars.copy() # Store a snapshot of the environment
                }
                
                for out in outputs:
                    self.edges[out] = edge
                continue
                
            if "=" in line:
                parts = line.split("=", 1)
                current_vars[parts[0].strip()] = parts[1].strip()
                
            i += 1

def get_target_name_from_ninja(ninja_file):
    if not ninja_file:
        return ""
    ninja_file = re.sub(r'^(?://)?build/toolchain/[^:]+:', '', ninja_file)
    ninja_file = re.sub(r'^clang_arm64_for_rust_host_build_tools/', '', ninja_file)
    base = os.path.basename(ninja_file)
    name, _ = os.path.splitext(base)
    return name

def normalize_target(path, edge, os_name='mac'):
    rule = edge["rule"]
    edge_file = edge.get("file", "")
    
    if path.startswith("./"):
        path = path[2:]
        
    path = path.replace("$:", ":")
    path = re.sub(r'(?<=.)//', '/', path)
    path = re.sub(r'^(?://)?build/toolchain/[^:]+:', '', path)
    
    if edge_file and edge_file.startswith("clang_arm64_for_rust_host_build_tools/"):
        if not path.startswith("clang_arm64_for_rust_host_build_tools/"):
            if not path.startswith("/"):
                path = "clang_arm64_for_rust_host_build_tools/" + path
    
    if rule in ["cxx", "cc"] or "cxx" in rule or "cc" in rule:
        target_name = get_target_name_from_ninja(edge_file)
        if target_name:
            toolchain_match = re.match(r'^(clang_arm64_for_rust_host_build_tools/)?(obj/.*)$', path)
            if toolchain_match:
                toolchain = toolchain_match.group(1) or ""
                obj_path = toolchain_match.group(2)
                dir_part, filename = os.path.split(obj_path)
                
                gong_matched = False
                for prefix in [target_name, "lib" + target_name]:
                    pattern = r'^' + re.escape(prefix) + r'\.(.+)\.(?:cc|c|cpp|S|mm|m)\.o$'
                    match = re.match(pattern, filename)
                    if match:
                        source_part = match.group(1)
                        obj_path = os.path.join(dir_part, target_name, source_part)
                        gong_matched = True
                        break
                        
                if not gong_matched:
                    if target_name in dir_part.split("/"):
                        obj_path = re.sub(r'\.o$', '', obj_path)
                        
                path = toolchain + obj_path
    
    is_executable = False
    if rule in ["link", "rust_bin"] or "rust_bin" in rule:
        is_executable = True
        
    if is_executable:
        match = re.match(r'^(clang_arm64_for_rust_host_build_tools/)?obj/(?:.*/)?([^/]+)$', path)
        if match:
            toolchain = match.group(1) or ""
            name = match.group(2)
            path = toolchain + name
            
    if rule == "solink":
        path = os.path.basename(path)
        if path.endswith(".so") and os_name == "mac":
            path = path[:-3] + ".dylib"
        if path.endswith(".dylib.TOC") and os_name == "mac":
            path = path[:-4]
            
    # Shared library name mappings due to Gong bugs:
    shared_lib_mappings = {
        "libicui18n.dylib": "libthird_party_icu_icui18n.dylib",
        "libicui18n_hidden_visibility.dylib": "libthird_party_icu_icui18n_hidden_visibility.dylib",
        "libicuuc_private.dylib": "libicuuc.dylib",
        "libicuuc_private_hidden_visibility.dylib": "libicuuc_hidden_visibility.dylib",
        "libzlib.dylib": "libchrome_zlib.dylib",
        "liblibc++.dylib": "libc++_chrome.dylib",
        "libabsl.dylib": "libthird_party_abseil-cpp_absl.dylib",
        "liballocator_base.dylib": "libthird_party_partition_alloc_src_partition_alloc_allocator_base.dylib",
        "liballocator_core.dylib": "libthird_party_partition_alloc_src_partition_alloc_allocator_core.dylib",
        "liballocator_shim.dylib": "libthird_party_partition_alloc_src_partition_alloc_allocator_shim.dylib",
        "libraw_ptr.dylib": "libthird_party_partition_alloc_src_partition_alloc_raw_ptr.dylib",
        "libprotobuf_lite.dylib": "libthird_party_protobuf_protobuf_lite.dylib",
    }
    
    toolchain_prefix = ""
    target_path = path
    if path.startswith("clang_arm64_for_rust_host_build_tools/"):
        toolchain_prefix = "clang_arm64_for_rust_host_build_tools/"
        target_path = path[len(toolchain_prefix):]
        
    if target_path in shared_lib_mappings:
        path = toolchain_prefix + shared_lib_mappings[target_path]
        
    return path

def resolve_var(var_name, edge, parser):
    # Resolve variable for a given edge.
    # Look in edge local vars first, then in edge env (which is the scope snapshot).
    
    val = edge["vars"].get(var_name)
    if val is None:
        val = edge["env"].get(var_name)
        
    if val is None:
        return ""
        
    # Simple recursive resolution (handles $var and ${var})
    def replace_func(match):
        name = match.group(1) or match.group(2)
        return resolve_var(name, edge, parser)
        
    # Regex to match $name or ${name}
    pattern = r'\$(?:\{([a-zA-Z0-9_]+)\}|([a-zA-Z0-9_]+))'
    
    limit = 10
    while limit > 0 and '$' in val:
        new_val = re.sub(pattern, replace_func, val)
        if new_val == val:
            break
        val = new_val
        limit -= 1
        
    return val

def compare_edges(def_edge, gong_edge, def_parser, gong_parser, variables_to_compare):
    diffs = {}
    for var in variables_to_compare:
        def_val = resolve_var(var, def_edge, def_parser)
        gong_val = resolve_var(var, gong_edge, gong_parser)
        
        if def_val != gong_val:
            diffs[var] = (def_val, gong_val)
    return diffs

def compare_subninja(target_subninja, default_parser, gong_parser, variables_to_compare):
    # Filter edges belonging to the target subninja
    default_edges = {out: edge for out, edge in default_parser.edges.items() if edge.get("file") == target_subninja}
    gong_edges = {out: edge for out, edge in gong_parser.edges.items() if edge.get("file") == target_subninja}
    
    markdown = []
    markdown.append(f"## Subninja: `{target_subninja}`\n")
    markdown.append(f"- Found {len(default_edges)} edges in Default")
    markdown.append(f"- Found {len(gong_edges)} edges in Gong\n")
    
    if not default_edges and not gong_edges:
        markdown.append("No edges found in either Default or Gong.\n")
        return "".join(markdown)
        
    # Match edges
    def get_edge_key(out, edge):
        if edge["rule"] in ["cxx", "cc"]:
            if edge["inputs"]:
                return ("compile", edge["inputs"][0])
        # Fallback to normalized output
        return ("other", normalize_target(out, edge))
        
    default_mapped = {}
    for out, edge in default_edges.items():
        key = get_edge_key(out, edge)
        default_mapped[key] = (out, edge)
        
    gong_mapped = {}
    for out, edge in gong_edges.items():
        key = get_edge_key(out, edge)
        gong_mapped[key] = (out, edge)
        
    dm_keys = set(default_mapped.keys())
    gm_keys = set(gong_mapped.keys())
    
    missing = dm_keys - gm_keys
    extra = gm_keys - dm_keys
    common = dm_keys & gm_keys
    
    markdown.append("### Edge Matching Results")
    markdown.append(f"- **Common edges**: {len(common)}")
    markdown.append(f"- **Missing in Gong**: {len(missing)}")
    markdown.append(f"- **Extra in Gong**: {len(extra)}\n")
    
    if missing:
        markdown.append("#### Missing edges in Gong:")
        for k in sorted(missing):
            markdown.append(f"- `{k}`")
        markdown.append("")
            
    if extra:
        markdown.append("#### Extra edges in Gong:")
        for k in sorted(extra):
            markdown.append(f"- `{k}`")
        markdown.append("")
            
    grouped_diffs = {} # diff_signature -> list of keys
    
    for key in sorted(common):
        def_out, def_edge = default_mapped[key]
        gong_out, gong_edge = gong_mapped[key]
        
        diffs = compare_edges(def_edge, gong_edge, default_parser, gong_parser, variables_to_compare)
        
        deps_diff = {}
        if def_edge["implicit"] != gong_edge["implicit"]:
            deps_diff["implicit"] = (tuple(def_edge["implicit"]), tuple(gong_edge["implicit"]))
        if def_edge["order_only"] != gong_edge["order_only"]:
            deps_diff["order_only"] = (tuple(def_edge["order_only"]), tuple(gong_edge["order_only"]))
            
        if diffs or deps_diff:
            diffs_sig = tuple(sorted((k, v) for k, v in diffs.items()))
            deps_sig = tuple(sorted((k, v) for k, v in deps_diff.items()))
            signature = (def_edge["rule"], gong_edge["rule"], diffs_sig, deps_sig)
            
            if signature not in grouped_diffs:
                grouped_diffs[signature] = []
            grouped_diffs[signature].append(key)
            
    if not grouped_diffs:
        markdown.append("### Variable & Dependency Comparison\n")
        markdown.append("No differences found in common edges variables.\n")
    else:
        markdown.append(f"### Variable & Dependency Comparison (Found {len(grouped_diffs)} distinct types of differences)\n")
        
        for i, (signature, keys) in enumerate(sorted(grouped_diffs.items(), key=lambda x: len(x[1]), reverse=True)):
            def_rule, gong_rule, diffs_sig, deps_sig = signature
            markdown.append(f"#### Diff Type {i+1} (Affects {len(keys)} targets)")
            markdown.append(f"- **Rules**: `{def_rule}` (Default) vs `{gong_rule}` (Gong)")
            
            markdown.append("- **Example targets**:")
            for k in keys[:3]:
                def_out, _ = default_mapped[k]
                gong_out, _ = gong_mapped[k]
                markdown.append(f"  - `{k}` (Default: `{def_out}`, Gong: `{gong_out}`)")
            if len(keys) > 3:
                markdown.append(f"  - ... and {len(keys) - 3} more")
                
            if diffs_sig:
                markdown.append("- **Variable differences**:")
                for var, (d_val, g_val) in diffs_sig:
                    markdown.append(f"  - **Var `{var}`**:")
                    markdown.append(f"    - *Default*: `{d_val}`")
                    markdown.append(f"    - *Gong*: `{g_val}`")
            
            if deps_sig:
                markdown.append("- **Dependency differences**:")
                for dep_type, (d_deps, g_deps) in deps_sig:
                    markdown.append(f"  - **{dep_type.capitalize()}**:")
                    markdown.append(f"    - *Default*: `{d_deps}`")
                    markdown.append(f"    - *Gong*: `{g_deps}`")
            markdown.append("")
            
        total_diff_targets = sum(len(keys) for keys in grouped_diffs.values())
        markdown.append(f"**Total targets with differences**: {total_diff_targets} (out of {len(common)})\n")
        
    return "".join(markdown)

def is_v8_dir(d):
    readme_path = os.path.join(d, "README.md")
    if not os.path.exists(readme_path):
        return False
    try:
        with open(readme_path, "r") as f:
            first_line = f.readline().strip()
            return first_line == "V8 JavaScript Engine"
    except Exception:
        return False

def run_cmd(cmd, cwd=None):
    print(f"Running: {cmd} (cwd={cwd})", file=sys.stderr)
    res = subprocess.run(cmd, shell=True, cwd=cwd, stdout=sys.stderr)
    if res.returncode != 0:
        print(f"Command failed: {cmd}", file=sys.stderr)
        sys.exit(1)

def main():
    parser = argparse.ArgumentParser(description="Compare Subninja contents.")
    parser.add_argument("--gong-dir", help="Path to gong checkout")
    args = parser.parse_args()
    
    v8_dir = os.getcwd()
    if not is_v8_dir(v8_dir):
        print("Error: Must be run from a V8 checkout directory.", file=sys.stderr)
        sys.exit(1)
        
    gong_dir = args.gong_dir
    if not gong_dir:
        if not sys.stdin.isatty():
            print("Error: --gong-dir must be provided in non-interactive environment.", file=sys.stderr)
            sys.exit(1)
        try:
            gong_dir = input("Enter path to gong checkout: ").strip()
        except EOFError:
            print("Error: --gong-dir must be provided.", file=sys.stderr)
            sys.exit(1)
            
    if not gong_dir or not os.path.isdir(gong_dir):
        print(f"Error: Invalid gong directory: {gong_dir}", file=sys.stderr)
        sys.exit(1)
        
    gong_dir = os.path.abspath(gong_dir)
    
    # Run gn gen out/Default in v8_dir
    run_cmd("gn gen out/Default", cwd=v8_dir)
    
    # Run gong in gong_dir
    gong_out_dir = os.path.join(v8_dir, "out", "Gong")
    gong_cmd = f"go run main.go gen -root {v8_dir} {gong_out_dir}"
    run_cmd(gong_cmd, cwd=gong_dir)
    
    default_build_dir = os.path.join(v8_dir, "out", "Default")
    gong_build_dir = os.path.join(v8_dir, "out", "Gong")
    
    subninjas = [
        "obj/v8_libbase.ninja",
        "obj/buildtools/third_party/libc++/libc++.ninja"
    ]
    
    print(f"Parsing Default from {default_build_dir}...", file=sys.stderr)
    default_parser = NinjaParser(default_build_dir)
    default_parser.parse("build.ninja")
    
    print(f"Parsing Gong from {gong_build_dir}...", file=sys.stderr)
    gong_parser = NinjaParser(gong_build_dir)
    gong_parser.parse("build.ninja")
    
    variables_to_compare = ["defines", "include_dirs", "cflags", "cflags_cc", "ldflags", "libs"]
    
    print("# Subninja Content Comparison Report\n")
    print(f"Compared variables: {variables_to_compare}\n")
    
    for subninja in subninjas:
        print(f"Comparing {subninja}...", file=sys.stderr)
        report = compare_subninja(subninja, default_parser, gong_parser, variables_to_compare)
        print(report)

if __name__ == "__main__":
    main()
