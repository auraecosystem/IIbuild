#!/bin/bash

# Repo root
cd "$(dirname ${BASH_SOURCE[0]})/../.."

if [[ ! -d .jj ]]; then
  jj git init --colocate .
  ln -sf "$(realpath infra/jj/config.toml)" .jj/repo/config.toml
fi

echo "Reminder: If you haven't already, we recommend joining https://groups.google.com/g/chromium-jj-users"
