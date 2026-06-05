import argparse
import os
import re
import subprocess
import sys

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
        self.edges = {} # output -> {rule, inputs, implicit, order_only, vars, file}
        self.rules = {}
        self.global_vars = {}
        
    def parse(self, filepath, current_vars=None):
        if current_vars is None:
            current_vars = self.global_vars.copy()
        else:
            current_vars = current_vars.copy()
            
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
                self.parse(unescape_ninja_path(sub_path), current_vars)
                i += 1
                continue
                
            if line.startswith("include "):
                inc_path = line.split(None, 1)[1].strip()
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
                    "file": filepath
                }
                
                for out in outputs:
                    self.edges[out] = edge
                continue
                
            if "=" in line:
                parts = line.split("=", 1)
                current_vars[parts[0].strip()] = parts[1].strip()
                self.global_vars[parts[0].strip()] = parts[1].strip()
                
            i += 1

def get_target_name_from_ninja(ninja_file):
    if not ninja_file:
        return ""
    # Remove toolchain prefix if any
    ninja_file = re.sub(r'^(?://)?build/toolchain/[^:]+:', '', ninja_file)
    ninja_file = re.sub(r'^clang_arm64_for_rust_host_build_tools/', '', ninja_file)
    
    base = os.path.basename(ninja_file)
    name, _ = os.path.splitext(base)
    return name

def normalize_target(path, edge, os_name='mac'):
    rule = edge["rule"]
    edge_file = edge.get("file", "")
    
    # Remove ./ prefix
    if path.startswith("./"):
        path = path[2:]
        
    # Unescape escaped colons that might have survived
    path = path.replace("$:", ":")
    
    # Normalize double slashes in the middle of the path (Gong bug)
    path = re.sub(r'(?<=.)//', '/', path)
    
    # Strip toolchain prefix
    # e.g., //build/toolchain/mac:clang_arm64_for_rust_host_build_tools/foo -> clang_arm64_for_rust_host_build_tools/foo
    # or build/toolchain/mac:clang_arm64_for_rust_host_build_tools/foo -> clang_arm64_for_rust_host_build_tools/foo
    path = re.sub(r'^(?://)?build/toolchain/[^:]+:', '', path)
    
    # Host toolchain prefixing (Gong bug: some host targets lack toolchain prefix in name)
    if edge_file and edge_file.startswith("clang_arm64_for_rust_host_build_tools/"):
        if not path.startswith("clang_arm64_for_rust_host_build_tools/"):
            if not path.startswith("/"):
                path = "clang_arm64_for_rust_host_build_tools/" + path
    
    # Object files mapping
    if rule == "cxx" or "cxx" in rule or rule == "cc" or "cc" in rule:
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
    
    # Executable mapping (move to root of toolchain/build dir)
    is_executable = False
    if rule == "link" or rule == "rust_bin" or "rust_bin" in rule:
        is_executable = True
        
    if is_executable:
        match = re.match(r'^(clang_arm64_for_rust_host_build_tools/)?obj/(?:.*/)?([^/]+)$', path)
        if match:
            toolchain = match.group(1) or ""
            name = match.group(2)
            path = toolchain + name
            
    # Shared library mapping
    if rule == "solink":
        # Default places shared libraries in the root build directory.
        # Gong places them in obj/ subdirectories.
        # Normalize by moving Gong's libraries to root (strip directory path).
        path = os.path.basename(path)
        if path.endswith(".so") and os_name == "mac":
            path = path[:-3] + ".dylib"
        # If it is a TOC file, normalize it to the dylib
        if path.endswith(".dylib.TOC") and os_name == "mac":
            path = path[:-4]
            
    # Proc macro mapping (Gong bug: built as rlib in obj/, Default: dylib in root)
    is_proc_macro = False
    if "rust_macro" in rule:
        is_proc_macro = True
    elif edge_file and "lib__proc_macro.ninja" in edge_file:
        is_proc_macro = True
        
    if is_proc_macro:
        match = re.match(r'^(clang_arm64_for_rust_host_build_tools/)?obj/(?:.*/)?([^/]+)$', path)
        if match:
            toolchain = match.group(1) or ""
            name = match.group(2)
            if name.endswith(".rlib"):
                name = name[:-5] + ".dylib"
            path = toolchain + name
            
    # Rust stdlib mapping (for target toolchain)
    # obj/build/rust/std/rules/libfoo_bar.rlib -> local_rustc_sysroot/lib/rustlib/aarch64-apple-darwin/lib/libfoo_bar.rlib
    if rule == "rust_rlib" or "rust_rlib" in rule:
        match = re.match(r'^obj/build/rust/std/rules/(lib.*\.rlib)$', path)
        if match:
            path = f"local_rustc_sysroot/lib/rustlib/aarch64-apple-darwin/lib/{match.group(1)}"
            
        # Third-party rust libs mapping (remove /lib/ subdirectory)
        # e.g., obj/third_party/rust/foo/v1/lib/libfoo.rlib -> obj/third_party/rust/foo/v1/libfoo.rlib
        match2 = re.match(r'^(.*obj/third_party/rust/[^/]+/[^/]+)/lib/(lib[^/]+\.rlib)$', path)
        if match2:
            path = match2.group(1) + "/" + match2.group(2)
            
    # Phony target flattening (phony/path/name -> phony/name)
    match_phony = re.match(r'^(clang_arm64_for_rust_host_build_tools/)?phony/(?:.*/)?([^/]+)$', path)
    if match_phony:
        toolchain = match_phony.group(1) or ""
        name = match_phony.group(2)
        path = toolchain + "phony/" + name
        
    # Shared library name mappings due to Gong bugs:
    # 1. Ignores explicit output_name overrides.
    # 2. Ignores generated output_name in component template.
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
    
    # Apply mapping to the basename if it matches, but preserve toolchain prefix if any
    toolchain_prefix = ""
    target_path = path
    if path.startswith("clang_arm64_for_rust_host_build_tools/"):
        toolchain_prefix = "clang_arm64_for_rust_host_build_tools/"
        target_path = path[len(toolchain_prefix):]
        
    if target_path in shared_lib_mappings:
        path = toolchain_prefix + shared_lib_mappings[target_path]
        
    return path


def should_ignore(target, edge=None):
    if target.endswith(".rsp.rust") or target.endswith(".rustflags.json"):
        return True
    if "build/modules" in target:
        return True
    if target in ["allocator_shim", "raw_ptr"]:
        return True
    
    # Gong versions of module phonies (since they lack build/modules in path)
    # Also ignore them if they have toolchain prefix.
    MODULE_NAMES_TO_IGNORE = {
        "alloca", "pthread", "ptrauth", "runetype", "sched", "nl_types", 
        "os_availability", "unistd", "xlocale", "unwind", "libunwind",
        "std", "all_modules", "TargetConditionals", "executable_deps",
        "deps", "common_deps_without_libcxx", "default_exe_manifest", 
        "dlclose_shim", "google_protobuf_timestamp_lite_proto_input_group", 
        "libunwind_modulemap_file", "llvm-libc-shared", "llvm-symbolizer_data", 
        "posix", "sdk_inputs", "struct_proto_input_group", "toolchain_marker_clang_arm64", 
        "v8_android_test_runner_deps", "v8_python_base", "v8_tracing", "zoslib"
    }
    
    match = re.search(r'phony/([^/]+)$', target)
    if match:
        name = match.group(1)
        if (name.startswith("_") or 
            name.startswith("DarwinFoundation") or 
            name.startswith("std_") or 
            name in MODULE_NAMES_TO_IGNORE):
            return True
            
    # Ignore all phony targets in host toolchain
    if edge:
        edge_file = edge.get("file", "")
        if edge_file and edge_file.startswith("clang_arm64_for_rust_host_build_tools/"):
            if target.startswith("phony/") or target.startswith("clang_arm64_for_rust_host_build_tools/phony/"):
                return True
        
    return False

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
    parser = argparse.ArgumentParser(description="Compare Ninja files.")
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
    
    print("Parsing Default...", file=sys.stderr)
    default_parser = NinjaParser(default_build_dir)
    default_parser.parse("build.ninja")
    
    print("Parsing Gong...", file=sys.stderr)
    gong_parser = NinjaParser(gong_build_dir)
    gong_parser.parse("build.ninja")
    
    # Map normalized target to original target and edge
    default_mapped = {}
    for out, edge in default_parser.edges.items():
        if should_ignore(out, edge):
            continue
        norm = normalize_target(out, edge)
        default_mapped[norm] = (out, edge)
        
    gong_mapped = {}
    for out, edge in gong_parser.edges.items():
        if should_ignore(out, edge):
            continue
        norm = normalize_target(out, edge)
        gong_mapped[norm] = (out, edge)
        
    dm_keys = set(default_mapped.keys())
    gm_keys = set(gong_mapped.keys())
    
    missing = dm_keys - gm_keys
    extra = gm_keys - dm_keys
    common = dm_keys & gm_keys
    
    print("# Ninja Build Graph Comparison Report\n")
    
    print("## Summary Table\n")
    print("| Metric | Count |")
    print("| :--- | :--- |")
    print(f"| Default unique targets | {len(dm_keys)} |")
    print(f"| Gong unique targets | {len(gm_keys)} |")
    print(f"| Missing in Gong (normalized) | {len(missing)} |")
    print(f"| Extra in Gong (normalized) | {len(extra)} |")
    print(f"| Common (normalized) | {len(common)} |\n")
    
    if missing:
        print("## Top 20 Missing in Gong\n")
        for m in sorted(missing)[:20]:
            orig, edge = default_mapped[m]
            print(f"- `{m}`")
            print(f"  - **Original**: `{orig}`")
            print(f"  - **Rule**: `{edge['rule']}`")
            print(f"  - **File**: `{edge['file']}`")
        print("")
            
    if extra:
        print("## Top 20 Extra in Gong\n")
        for e in sorted(extra)[:20]:
            orig, edge = gong_mapped[e]
            print(f"- `{e}`")
            print(f"  - **Original**: `{orig}`")
            print(f"  - **Rule**: `{edge['rule']}`")
            print(f"  - **File**: `{edge['file']}`")
        print("")

if __name__ == "__main__":
    main()
