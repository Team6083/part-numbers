# Contributing

Thanks for helping out. Please open an issue before starting large changes.

## Setup

* Go (the version in `go.mod`) and Docker. Tests start MongoDB as a replica set
  with testcontainers, so Docker must be running.

## Before opening a pull request

```sh
gofmt -l .          # must print nothing
go vet ./...
golangci-lint run   # staticcheck is enabled in .golangci.yml
go test -race ./...
npx @redocly/cli lint api/openapi.yaml
```

## Guidelines

* Keep `api/openapi.yaml` in step with any change to the HTTP API.
* Business code goes through the numbering-scheme interface and the authorizer; do
  not read scheme-specific data or parse codes elsewhere.
* Code, comments and repository documentation are in English.
* Do not add organization-specific hostnames, accounts or internal URLs to the repo.
* Releases are cut by publishing a GitHub Release that creates a `vX.Y.Z` tag
  (`vX.Y.Z-rc.N` for pre-releases). Breaking changes and upgrade notes go in the
  release description; there is no CHANGELOG file.
