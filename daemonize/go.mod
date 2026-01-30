module go.chromium.org/build/daemonize

go 1.25.6

require go.chromium.org/build/utils/filelock v0.0.0-00010101000000-000000000000

require golang.org/x/sys v0.40.0 // indirect

replace go.chromium.org/build/utils/filelock => ../utils/filelock
