#!/bin/bash -eu

fish -c 'cd ~/build/siso && go build' && fish -c "cd ~/chromium/src && GOTRACEBACK=single SISO_FSMONITOR=watchman SISO_PATH=~/build/siso/siso SISO_DEBUG=1 siso ninja -C ~/chromium/src/out/$1 chrome/installer/mini_installer:lib"
