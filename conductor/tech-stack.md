# Tech Stack

## Programming Language
- Go

## Frameworks and Libraries
- Primarily standard Go libraries are used across the projects.

## Key Tools
- **Siso:** A key tool for build process orchestration. It is a drop-in replacement for ninja.
- **Gong:** A prototype tool designed as a drop-in replacement for GN, our tool that generates ninja files.

## Databases
- No databases are used

## Infrastructure
- The tools themselves are just built and tested with `go build` and `go test`
- Testing changes to these tools will require running the tools on a chromium checkout.
