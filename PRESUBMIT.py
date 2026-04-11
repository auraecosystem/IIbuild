# Copyright 2025 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.
"""Top-level presubmit script for build.

See http://dev.chromium.org/developers/how-tos/depottools/presubmit-scripts for
details on the presubmit API built into gcl.
"""

PRESUBMIT_VERSION = '2.0.0'
USE_PYTHON3 = True

DISABLED_PYLINT_WARNINGS = [
    'no-init',  # Class has no __init__ method
    'super-init-not-called',  # __init__ method from base class is not called
    'cyclic-import',
    'unused-argument',
    'import-outside-toplevel',
    'inconsistent-return-statements',
    'no-member',
    'no-value-for-parameter',
    'stop-iteration-return',
    'subprocess-run-check',
    # TODO(crbug.com/441191932): Re-enable these checks.
    # ************* Module action
    # siso/subcmd/ninja/testdata/TestBuild_CopyLocalOut/tools/action.py:21:8: W0612: Unused variable 'i' (unused-variable)
    # ************* Module clang++
    # siso/subcmd/ninja/testdata/TestBuild_Cleandead/tools/clang++.py:24:12: W0622: Redefining built-in 'input' (redefined-builtin)
    # ************* Module link
    # siso/subcmd/ninja/testdata/TestBuild_EdgeRule/tools/link.py:19:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_EdgeRule_solibs/tools/link.py:19:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_EdgeRule_solibs_recursive/tools/link.py:19:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_EdgeRule_stamp_solibs/tools/link.py:20:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # ************* Module ar
    # siso/subcmd/ninja/testdata/TestBuild_EdgeRule/tools/ar.py:20:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_Local_Inputs/tools/action.py:17:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # ************* Module gen
    # siso/subcmd/ninja/testdata/TestBuild_RemovedArtifact/tools/gen.py:8:0: W0622: Redefining built-in 'input' (redefined-builtin)
    # ************* Module archive
    # siso/subcmd/ninja/testdata/TestBuild_OutputDir/tools/archive.py:19:8: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_Restat/tools/action.py:17:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_RestatMultiout/tools/action.py:18:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_Restat_RestatContent/tools/action.py:17:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # ************* Module action2
    # siso/subcmd/ninja/testdata/TestBuild_RestatMultiout/tools/action2.py:17:6: W0622: Redefining built-in 'input' (redefined-builtin)
    # siso/subcmd/ninja/testdata/TestBuild_offline/tools/gen.py:9:0: W0622: Redefining built-in 'input' (redefined-builtin)
    'redefined-builtin',
    # ************* Module action
    # siso/subcmd/ninja/testdata/TestBuild_CopyLocalOut/tools/action.py:21:8: W0612: Unused variable 'i' (unused-variable)
    'unused-variable',
]

THIRD_PARTY_DIRS = [
    'siso/third_party',
]

_GO_CIPD_PACKAGE = 'infra/3pp/tools/go/${platform} version:3@1.26.2'


def CheckChange(input_api, output_api):
  # Default source file filter doesn't include Go.
  # e.g. CheckChangeHasNoTabs would conflict since gofmt enforces tabs.
  source_file_filter_incl_go = lambda path: input_api.FilterSourceFile(
      path,
      files_to_check=list(input_api.DEFAULT_FILES_TO_CHECK) + [
          r'.+\.go$',
      ],
      files_to_skip=[
          r'.*pb[^/]*\.go$',
      ] + [rf'{d}/.*' for d in THIRD_PARTY_DIRS])

  results = []
  results += input_api.canned_checks.CheckDoNotSubmit(input_api, output_api)
  results += input_api.canned_checks.CheckChangeHasNoTabs(
      input_api, output_api)
  results += input_api.canned_checks.CheckPatchFormatted(
      input_api, output_api, check_clang_format=False)
  results += input_api.canned_checks.CheckChangeHasNoStrayWhitespace(
      input_api, output_api, source_file_filter=source_file_filter_incl_go)
  results += input_api.canned_checks.CheckInclusiveLanguage(
      input_api, output_api)
  results += input_api.canned_checks.CheckLicense(
      input_api, output_api, source_file_filter=source_file_filter_incl_go)

  return results


def CheckGoWorkspace(input_api, output_api):
  """Check that go.work and the on-disk Go modules are in sync."""
  repo_root = input_api.change.RepositoryRoot()
  go, _, _ = _SetupGoEnv(input_api)

  try:
    go_work = input_api.json.loads(
        input_api.subprocess.check_output([go, 'work', 'edit', '-json'],
                                          cwd=repo_root,
                                          text=True))
  except (input_api.subprocess.CalledProcessError, FileNotFoundError):
    return []

  workspace_dirs = set()
  for use in (go_work.get('Use') or []):
    workspace_dirs.add(use['DiskPath'].removeprefix('./'))

  on_disk = set()
  for go_mod in input_api.glob(
      input_api.os_path.join(repo_root, '*', 'go.mod')):
    on_disk.add(input_api.os_path.basename(input_api.os_path.dirname(go_mod)))

  results = []
  missing = sorted(on_disk - workspace_dirs)
  if missing:
    results.append(
        output_api.PresubmitError(
            'Go modules not listed in go.work: %s\n'
            'Run: go work use %s' %
            (', '.join(missing), ' '.join('./' + m for m in missing))))
  stale = sorted(workspace_dirs - on_disk)
  if stale:
    results.append(
        output_api.PresubmitError(
            'go.work references modules that no longer exist: %s\n'
            'Run: go work edit %s' %
            (', '.join(stale), ' '.join('-dropuse ./' + m for m in stale))))
  return results


def CheckGoChanges(input_api, output_api):
  file_filter = lambda path: input_api.FilterSourceFile(
      path,
      files_to_check=[r'.*\.go$'],
      files_to_skip=THIRD_PARTY_DIRS + [r'.*\.pb\.go$', r'.*\.gen\.go$'])
  affected_files = sorted(
      [
          # TODO(b/430465030): Fix this.
          # pylint: disable=unnecessary-comprehension
          f for f in input_api.AffectedFiles(
              include_deletes=False, file_filter=file_filter)
      ],
      key=lambda source: source.AbsoluteLocalPath())
  if not affected_files:
    return []

  # Set up Go toolchain (fetched from CIPD on presubmit bots, $PATH locally).
  go, gofmt, env = _SetupGoEnv(input_api)

  # golangci-lint should always be fetched to ensure errors are consistent
  # between local developer machines and presubmit bots.
  cipd_root = _EnsureCipd(
      input_api, 'infra/3pp/tools/golangci-lint/${platform} '
      'version:3@2.9.0.prebuilt\n')
  golangci_lint = input_api.os_path.join(cipd_root, 'golangci-lint')

  # Make sure Go is available on $PATH.
  try:
    input_api.subprocess.check_call([go, 'version'],
                                    stdout=input_api.subprocess.PIPE,
                                    stderr=input_api.subprocess.PIPE)
  except input_api.subprocess.CalledProcessError as e:
    return [
        output_api.PresubmitPromptOrNotify(
            f"go isn't available on your $PATH: {e}")
    ]

  # Run `go fmt` on files individually.
  bad = []
  for f in affected_files:
    try:
      stdout, _ = input_api.subprocess.check_call_out(
          [gofmt, '-s', '-d', f.LocalPath()],
          stdout=input_api.subprocess.PIPE,
          stderr=input_api.subprocess.PIPE)
      if stdout.strip():
        bad.append(f)
    except input_api.subprocess.CalledProcessError as e:
      return [output_api.PresubmitError(f'gofmt failed to run: {e}')]
  if bad:
    return [
        output_api.PresubmitError(('Found badly formatted Go file(s). '
                                   'Run `gofmt -s -w .` to fix them.'), bad)
    ]

  # Run `golangci-lint` on folders.
  dirs = {
      input_api.os_path.dirname(f.AbsoluteLocalPath()):
          input_api.os_path.dirname(f.LocalPath()) for f in affected_files
  }
  if input_api.is_committing:
    error_type = output_api.PresubmitError
  else:
    error_type = output_api.PresubmitPromptWarning

  tests = []
  for absolute, pretty in sorted(dirs.items()):
    kwargs = {'cwd': absolute}
    if env:
      kwargs['env'] = env
    tests.append(
        input_api.Command(
            name=f'Check golangci-lint on {pretty}',
            cmd=[
                golangci_lint, 'run', '--timeout=15m',
                '--allow-parallel-runners', '.'
            ],
            kwargs=kwargs,
            message=error_type))
  # Verify that modules with cross-module dependencies still build without
  # go.work (i.e. as external consumers would see them). This catches the
  # case where a cross-module API change works within the workspace but
  # breaks standalone builds for external consumers.
  #
  # Build the cross-module dependency map automatically by parsing go.work
  # for the list of workspace modules, then scanning each module's go.mod
  # for require directives that reference sibling modules.
  cross_module_deps = _GetCrossModuleDeps(input_api, go=go, env=env)

  affected_modules = set()
  for f in affected_files:
    parts = f.LocalPath().split(input_api.os_path.sep)
    if len(parts) > 1:
      affected_modules.add(parts[0])

  for module, deps in cross_module_deps.items():
    if module not in affected_modules:
      continue
    mod_dir = input_api.os_path.join(input_api.change.RepositoryRoot(), module)
    standalone_env = env.copy()
    standalone_env['GOWORK'] = 'off'
    # If a dependency also changed in this CL, the standalone build may
    # fail because the dependency changes aren't published yet. Use a
    # warning so the developer can proceed and fix it in a follow-up CL.
    changed_deps = [d for d in deps if d in affected_modules]
    message = (
        output_api.PresubmitPromptWarning if changed_deps else error_type)
    tests.append(
        input_api.Command(
            name='Check standalone build of %s/ (GOWORK=off)' % module,
            cmd=[go, 'build', './...'],
            kwargs={
                'cwd': mod_dir,
                'env': standalone_env
            },
            message=message))

  return input_api.RunTests(tests)


def CheckPythonChanges(input_api, output_api):
  files_to_skip = list(input_api.DEFAULT_FILES_TO_SKIP)
  files_to_skip += [rf'{d}/.*' for d in THIRD_PARTY_DIRS]
  files_to_skip += _IgnoredPaths(input_api)
  return input_api.RunTests(
      input_api.canned_checks.GetPylint(
          input_api,
          output_api,
          files_to_skip=files_to_skip,
          disabled_warnings=DISABLED_PYLINT_WARNINGS,
          version='2.7',
      ))


def _EnsureCipd(input_api, ensure_file_content):
  """Fetch packages from CIPD into the shared .cipd_bin root."""
  cipd_root = input_api.os_path.join(input_api.change.RepositoryRoot(),
                                     '.cipd_bin')
  input_api.subprocess.check_call(
      [
          'cipd',
          'ensure',
          '-log-level',
          'warning',
          '-root',
          str(cipd_root),
          '-ensure-file',
          '-',
      ],
      stdin=ensure_file_content.encode('utf-8'),
      cwd=input_api.change.RepositoryRoot(),
  )
  return cipd_root


def _SetupGoEnv(input_api):
  """Set up the Go toolchain, fetching it from CIPD on presubmit bots.

  On local developer machines, Go is expected to be available on $PATH.
  On presubmit bots, Go is fetched from CIPD.

  Returns (go, gofmt, env).
  """
  env = input_api.environ.copy()
  if not (input_api.is_committing and input_api.gerrit):
    return 'go', 'gofmt', env
  cipd_root = _EnsureCipd(input_api, _GO_CIPD_PACKAGE + '\n')
  bin_dir = input_api.os_path.join(cipd_root, 'bin')
  env['PATH'] = bin_dir + ':' + env['PATH']
  return (input_api.os_path.join(bin_dir, 'go'),
          input_api.os_path.join(bin_dir, 'gofmt'), env)


def _GetCrossModuleDeps(input_api, go='go', env=None):
  """Use go tooling to find inter-module dependencies in the workspace.

  Returns a dict mapping module directory name to a list of sibling module
  directory names it depends on. Only modules with at least one cross-module
  dependency are included.
  """
  repo_root = input_api.change.RepositoryRoot()
  json = input_api.json
  if env is None:
    env = input_api.environ

  # Parse go.work for the list of workspace modules.
  try:
    go_work = json.loads(
        input_api.subprocess.check_output([go, 'work', 'edit', '-json'],
                                          cwd=repo_root,
                                          text=True))
  except (input_api.subprocess.CalledProcessError, FileNotFoundError):
    return {}

  if not go_work.get('Use'):
    return {}

  # For each workspace module, get its module path and requirements.
  # Maps module path -> directory name (e.g. "go.chromium.org/build/siso" -> "siso").
  workspace_paths = {}
  # Maps directory name -> list of required module paths.
  module_requires = {}
  for use in go_work['Use']:
    dirname = use['DiskPath'].removeprefix('./')
    try:
      go_mod = json.loads(
          input_api.subprocess.check_output([go, 'mod', 'edit', '-json'],
                                            cwd=input_api.os_path.join(
                                                repo_root, dirname),
                                            env={
                                                **env, 'GOWORK': 'off'
                                            },
                                            text=True))
    except input_api.subprocess.CalledProcessError:
      continue
    workspace_paths[go_mod['Module']['Path']] = dirname
    module_requires[dirname] = [
        r['Path'] for r in (go_mod.get('Require') or [])
    ]

  # Find which modules require sibling workspace modules.
  cross_deps = {}
  for dirname, requires in module_requires.items():
    deps = [workspace_paths[r] for r in requires if r in workspace_paths]
    if deps:
      cross_deps[dirname] = sorted(deps)

  return cross_deps


def _IgnoredPaths(input_api):
  # This computes the list if repository-root-relative paths which are
  # ignored by .gitignore files. There is probably a faster way to do this.
  status_output = input_api.subprocess.check_output(
      ['git', 'status', '--porcelain', '--ignored'], text=True)
  statuses = [(line[:2], line[3:]) for line in status_output.splitlines()]
  return [
      input_api.re.escape(path)
      for (mode, path) in statuses
      if mode in ('!!', '??') and not path.endswith('.pyc')
  ]
