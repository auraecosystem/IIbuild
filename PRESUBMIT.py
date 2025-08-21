# Copyright 2025 The Chromium Authors
# Use of this source code is governed by a BSD-style license that can be
# found in the LICENSE file.
"""Top-level presubmit script for build.

See http://dev.chromium.org/developers/how-tos/depottools/presubmit-scripts for
details on the presubmit API built into gcl.
"""

PRESUBMIT_VERSION = '2.0.0'
USE_PYTHON3 = True


def CheckChange(input_api, output_api):
  third_party_dirs = [
      'siso/third_party',
  ]
  files_to_skip = lambda path: input_api.FilterSourceFile(
      path,
      files_to_skip=[
          r'.*pb[^/]*\.go$',
      ] + [rf'{d}/.*' for d in third_party_dirs])

  results = []
  results += input_api.canned_checks.CheckDoNotSubmit(input_api, output_api)
  results += input_api.canned_checks.CheckChangeHasNoTabs(
      input_api, output_api, source_file_filter=files_to_skip)
  results += input_api.canned_checks.CheckChangeHasNoStrayWhitespace(
      input_api, output_api, source_file_filter=files_to_skip)
  results += input_api.canned_checks.CheckInclusiveLanguage(
      input_api, output_api)
  results += input_api.canned_checks.CheckLicense(
      input_api, output_api, source_file_filter=files_to_skip)

  go = 'go'
  if input_api.is_committing:
    cipd_root = input_api.os_path.join(input_api.change.RepositoryRoot(), '.cipd_bin')
    ensure_file_content = (
        "infra/3pp/tools/go/${platform} "
        "Tf3SZrWyvwG41VbGwWrdVUkS7Vqxa_Mh8vApnidVgUkC\n"
    )
    input_api.subprocess.check_call(
            [
                "cipd", "ensure",
                "-log-level", "warning",
                "-root", str(cipd_root),
                "-ensure-file", "-",
            ],
            stdin=ensure_file_content.encode('utf-8'),
            cwd=input_api.change.RepositoryRoot(),
        )
    go_bin_dir = input_api.os_path.join(cipd_root, 'bin')
    print(f'Checking for go executable in: {go_bin_dir}')
    if input_api.os_path.exists(go_bin_dir):
        dir_contents = input_api.os_listdir(go_bin_dir)
        print(f'Contents of bin directory: {dir_contents}')
    else:
        print('Error: bin directory does not exist!')
    go = input_api.os_path.join(cipd_root, 'bin', 'go')

  if input_api.is_windows:
    go += '.exe'

  try:
    stdout, stderr = input_api.subprocess.check_call_out(
        [go, 'version'],
        shell=True,
        stdout=input_api.subprocess.PIPE,
        stderr=input_api.subprocess.PIPE)
  except input_api.subprocess.CalledProcessError as e:
    results += [output_api.PresubmitPromptOrNotify(
        f'go isn\'t available on your $PATH: {e} stdout was: {stdout} and stderr was: {stderr}')]
    return results

  return results
