# part-numbers

A Go API that allocates part numbers for robotics projects. It hands out numbers of
the form `<prefix>-<code>` (for example `6083-23-P-0401`), records each item's name,
type and parent assembly, and computes the SVN folder path where its files belong.
Numbers are never reused. A project's prefix can be renamed by a server admin; old
prefixes keep resolving to the same items.

This repository contains only the API. The frontend lives in a separate repository.

## Features

* Organizations and projects, each with an immutable key; per-project numbering
  scheme (currently `xxyy`, the team's `<T>-<XXYY>` format).
* Item allocation, rename, re-parenting of assemblies, obsolete and restore.
* Lookup by full part number, including retired prefixes.
* Roles (viewer, editor, admin) bound to Keycloak groups, realm roles, client roles
  or users, at org or project level, plus server admins and project visibility.
* Optimistic concurrency with `ETag` and `If-Match` on all versioned resources.

## Quick start

Requirements: Go (version in `go.mod`), Docker, and a Keycloak realm (see
[docs/keycloak.md](docs/keycloak.md)).

Run the service and a single-node MongoDB replica set with Docker Compose:

```sh
OIDC_ISSUER=https://keycloak.example.com/realms/example \
ADMIN_ROLES=part-numbers-admin \
  docker compose -f examples/docker-compose.yml up --build
```

The API listens on `:8080` (`/api/v1`); `/healthz`, `/readyz` and `/metrics` are on
`:9090`.

To run from source against your own MongoDB replica set:

```sh
cp .env.example .env   # edit, then export the variables
go run ./cmd/part-numbers
```

## Development

```sh
gofmt -l .
go vet ./...
go test -race ./...   # needs Docker: tests start MongoDB with testcontainers
```

The OpenAPI contract test lives in the Go tests (added in a later phase).

## Documentation

* [docs/configuration.md](docs/configuration.md): environment variables.
* [docs/keycloak.md](docs/keycloak.md): Keycloak clients, mappers and roles.
* [api/openapi.yaml](api/openapi.yaml): the API contract (OpenAPI 3.1).
* [CONTRIBUTING.md](CONTRIBUTING.md), [SECURITY.md](SECURITY.md).

## Deviations from the implementation standard

None.

## License

Apache-2.0. See [LICENSE](LICENSE).
