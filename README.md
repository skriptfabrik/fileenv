# fileenv

[![CI](https://github.com/skriptfabrik/fileenv/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/skriptfabrik/fileenv/actions/workflows/ci.yml?query=branch%3Amain)
[![Release](https://img.shields.io/github/v/release/skriptfabrik/fileenv)](https://github.com/skriptfabrik/fileenv/releases/latest)

A tiny, dependency-free, statically linked binary that resolves Docker/Kubernetes-style
`*_FILE` secret references into plain environment variables, builds values such as
connection strings from `*_TEMPLATE` variables, and then `exec`s your actual
application — designed to run in `scratch` or `distroless` images that have no
shell.

```
DB_PASSWORD_FILE=/run/secrets/db_password
DATABASE_URL_TEMPLATE=postgres://app:${DB_PASSWORD:urlencode}@db/app
        │
        ▼
fileenv reads the file, then expands the template
        │
        ▼
DB_PASSWORD=<file contents>
DATABASE_URL=postgres://app:<encoded file contents>@db/app  →  exec("myapp", ...)
```

## Why

Docker Swarm and Kubernetes both mount secrets as files (typically under
`/run/secrets`), but many applications only know how to read configuration from
environment variables. The common workaround is a shell-based `docker-entrypoint.sh`
with a `file_env()` function (used by the official `postgres`, `mysql`, `wordpress`
images, among others). That approach requires a shell — which distroless/scratch
images intentionally don't have.

`fileenv` implements the same idea as a single static binary with no runtime
dependencies, so it also works in minimal, shell-less images.

The same gap shows up one step later: many applications only accept a single
connection string such as `DATABASE_URL`. A shell entrypoint would just run
`export DATABASE_URL="postgres://$DB_USER:$DB_PASSWORD@db/app"`. Compose and
Swarm can't do this for you, because they substitute variables before the
container starts, while the password only exists after fileenv has read the
secret file. `*_TEMPLATE` variables close that gap.

## Features

- Single static binary, no libc dependency (`CGO_ENABLED=0`)
- No shell, no package manager, no attack surface beyond the binary itself
- Reads any environment variable ending in `_FILE`, resolves the referenced file,
  sets the same variable name without the suffix, and removes the `_FILE`
  variable
- Expands any environment variable ending in `_TEMPLATE` (`${NAME}`,
  defaults, URL encoding), sets the same variable name without the suffix, and
  removes the `_TEMPLATE` variable — see [Templates](#templates)
- Replaces itself with the target process via `exec` (not fork) — the target
  process keeps PID 1, so signals like `SIGTERM` from `docker stop` /
  `docker service update` reach it directly, with no zombie-process risk and no
  need for a separate init system (e.g. tini)
- Trims a trailing newline from file contents (common with `echo`-generated secrets)
- ~2 MB binary, builds in seconds, multi-arch images published on every release

## How it works

1. `fileenv` iterates over its own environment.
2. For every variable `FOO_FILE=/path/to/file`, it reads `/path/to/file`, sets
   `FOO=<contents of the file>` (trailing `\n`/`\r\n` stripped), and removes
   `FOO_FILE`.
3. It reads the resulting environment again. For every variable
   `BAR_TEMPLATE=...`, it expands the placeholders, sets `BAR=<result>`, and
   removes `BAR_TEMPLATE`.
4. It looks up the command given as arguments (via `PATH` if not an absolute path).
5. It calls `exec()`, replacing itself with that command — the target process
   inherits the now-fully-populated environment.

If a file cannot be read or a template cannot be expanded, `fileenv` exits with
a non-zero status and an error message on stderr; it never silently continues
with a missing secret.

## Installation

### As a Docker base-image ingredient (recommended)

Copy the binary out of the published image into your own multi-stage build —
this is the pattern used by tools like `secrets-init` or `tini-static`:

```dockerfile
FROM ghcr.io/skriptfabrik/fileenv:2 AS fileenv

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=fileenv /usr/local/bin/fileenv /usr/local/bin/fileenv
COPY myapp /usr/local/bin/myapp

ENTRYPOINT ["/usr/local/bin/fileenv"]
CMD ["--", "/usr/local/bin/myapp"]
```

Images are published to both:

- GitHub Container Registry: `ghcr.io/skriptfabrik/fileenv`
- Docker Hub: `skriptfabrik/fileenv`

Available tags: `<major>`, `<major>.<minor>`, `<major>.<minor>.<patch>`, and
`latest` (tracks the most recent non-prerelease release). Pin to at least the
major tag (`:2`) in production.

### Prebuilt binaries

Every [release](https://github.com/skriptfabrik/fileenv/releases) includes
prebuilt binaries for the most common platforms, plus a `checksums.txt`:

| OS    | Architecture       | Archive                                 |
| ----- | ------------------ | --------------------------------------- |
| Linux | amd64              | `fileenv_<version>_linux_amd64.tar.gz`  |
| Linux | arm64              | `fileenv_<version>_linux_arm64.tar.gz`  |
| Linux | armv7              | `fileenv_<version>_linux_armv7.tar.gz`  |
| macOS | amd64              | `fileenv_<version>_darwin_amd64.tar.gz` |
| macOS | arm64 (Apple Sil.) | `fileenv_<version>_darwin_arm64.tar.gz` |

```sh
curl -LO https://github.com/skriptfabrik/fileenv/releases/latest/download/fileenv_<version>_linux_amd64.tar.gz
curl -LO https://github.com/skriptfabrik/fileenv/releases/latest/download/checksums.txt
sha256sum --ignore-missing -c checksums.txt
tar -xzf fileenv_<version>_linux_amd64.tar.gz
```

### Via `go install`

```sh
go install github.com/skriptfabrik/fileenv/v2@latest
```

## Usage

```sh
fileenv [--] <command> [args...]
```

The `--` is optional and only improves readability in Dockerfiles / Compose
files; `fileenv myapp --serve` and `fileenv -- myapp --serve` behave identically.

```sh
fileenv --version   # prints the build version and exits
```

### Docker Compose

```yaml
services:
  app:
    image: myapp
    entrypoint: ["fileenv", "--"]
    command: ["node", "server.js"]
    environment:
      DB_PASSWORD_FILE: /run/secrets/db_password
    volumes:
      - ./secrets/db_password:/run/secrets/db_password:ro
```

### Docker Swarm secrets

```yaml
services:
  app:
    image: myapp
    entrypoint: ["fileenv", "--"]
    command: ["node", "index.js"]
    secrets:
      - db_password
    environment:
      DB_PASSWORD_FILE: /run/secrets/db_password

secrets:
  db_password:
    external: true
```

Swarm mounts secrets at `/run/secrets/<secret_name>`; point the `_FILE` variable
at that path explicitly (the secret name and the desired environment variable
name don't have to match).

### Kubernetes

```yaml
env:
  - name: DB_PASSWORD_FILE
    value: /etc/secrets/db-password
volumeMounts:
  - name: db-password
    mountPath: /etc/secrets
    readOnly: true
```

## Templates

Variables ending in `_TEMPLATE` are expanded after all `_FILE` variables have
been resolved, so templates can use secrets read from files:

```yaml
services:
  app:
    image: myapp
    entrypoint: ["fileenv", "--"]
    command: ["node", "server.js"]
    secrets:
      - db_password
    environment:
      DB_USER: app
      DB_PASSWORD_FILE: /run/secrets/db_password
      DATABASE_URL_TEMPLATE: postgres://$${DB_USER}:$${DB_PASSWORD:urlencode}@db:5432/app
```

The application sees `DATABASE_URL=postgres://app:<encoded password>@db:5432/app`
and neither `DATABASE_URL_TEMPLATE` nor `DB_PASSWORD_FILE`.

> In Compose files, write `$${...}` so that Compose passes `${...}` through to
> the container instead of substituting it itself. Kubernetes manifests and
> Dockerfile `ENV` instructions with single quotes need no escaping.

### Syntax

| Syntax                       | Result                                                         |
| ---------------------------- | -------------------------------------------------------------- |
| `${NAME}`                    | Value of `NAME`. Error if `NAME` is unset.                     |
| `${NAME:-default}`           | Value of `NAME`, or `default` if `NAME` is unset **or empty**. |
| `${NAME:-}`                  | Value of `NAME`, or an empty string.                           |
| `${NAME:urlencode}`          | Value of `NAME`, percent-encoded.                              |
| `${NAME:urlencode:-default}` | Same with a default; the default is encoded as well.           |
| `$$`                         | A literal `$`.                                                 |

- `NAME` must match `[A-Za-z_][A-Za-z0-9_]*`.
- The default is literal text up to the first `}`; it can't contain `}` and is
  not expanded any further.
- `:urlencode` percent-encodes everything except the unreserved characters
  `A-Z a-z 0-9 - . _ ~` (RFC 3986), and a space becomes `%20`. The result is
  safe in every part of a URL, including user name and password.
- The following are errors: an unset variable without a default, a `$` that is
  not followed by `{` or `$` (e.g. shell-style `$NAME`), an unclosed `${`, an
  invalid name, and an unknown modifier.

There is deliberately nothing beyond this — no conditionals, loops or nested
expansion. If you need more, tools like `envsubst` or `gomplate` are a better
fit.

### Evaluation order

1. All `_FILE` variables are resolved.
2. All `_TEMPLATE` variables are expanded against the **same** snapshot of the
   environment taken after step 1.

Templates therefore see values read from files, but never the results of
other templates. A template can itself come from a file:
`DATABASE_URL_TEMPLATE_FILE=/run/secrets/db_url` is resolved to
`DATABASE_URL_TEMPLATE` in step 1 and expanded in step 2.

## Configuration

fileenv itself is configured via a small number of `FILEENV_*` environment
variables. These are never treated as candidates themselves, and are left in
the environment when the target process is exec'd.

| Variable                  | Purpose                                                                    |
| ------------------------- | -------------------------------------------------------------------------- |
| `FILEENV_FILE_SUFFIX`     | Suffix for file references instead of the default `_FILE` (e.g. `__FILE`). |
| `FILEENV_TEMPLATE_SUFFIX` | Suffix for templates instead of the default `_TEMPLATE`.                   |
| `FILEENV_EXCLUDE`         | Comma-separated list of variable names to skip.                            |
| `FILEENV_INCLUDE`         | Comma-separated list of variable names to process; all others are skipped. |

Neither suffix may be empty, and they must not end with one another (e.g.
`_FILE` and `_TEMPLATE_FILE`), because a variable ending in both would be
ambiguous. fileenv exits with an error otherwise.

`FILEENV_EXCLUDE` and `FILEENV_INCLUDE` apply to both file references and
templates. Use the full variable name including the suffix, e.g.
`FILEENV_INCLUDE=DB_PASSWORD_FILE,DATABASE_URL_TEMPLATE`. Note that
`FILEENV_INCLUDE` is an allowlist: templates that are not listed are skipped.

`FILEENV_EXCLUDE` and `FILEENV_INCLUDE` are mutually exclusive — setting both
makes fileenv exit with an error before resolving anything. If neither is
set, fileenv processes every variable ending in one of the configured
suffixes.

This is useful when a base image already sets an unrelated `_FILE`-suffixed
variable that isn't a secret reference — for example `SSL_CERT_FILE`, the
Go/OpenSSL convention for the system CA bundle path. Without excluding it,
fileenv would read the (often large) CA bundle into an `SSL_CERT` environment
variable, which can even exceed the kernel's environment size limit and make
the subsequent `exec` fail with "argument list too long":

```dockerfile
ENV FILEENV_EXCLUDE=SSL_CERT_FILE
```

## Behavior details / edge cases

- The suffixes are `_FILE` and `_TEMPLATE` by default; override them with
  `FILEENV_FILE_SUFFIX` and `FILEENV_TEMPLATE_SUFFIX` (see
  [Configuration](#configuration)).
- If both `FOO` and `FOO_FILE` (or `FOO_TEMPLATE`) are set, the suffixed
  variable wins and overwrites `FOO`. A template can still reference the
  original value via `${FOO}`.
- The original suffixed variable (e.g. `FOO_FILE`) is removed from the
  environment once resolved — the target process only ever sees the resolved
  `FOO`, not the file path or the template.
- Empty variable names (i.e. a variable literally named `_FILE` or
  `_TEMPLATE`) are ignored.
- File contents are used as-is except for a trimmed trailing `\r\n`/`\n` — no
  further parsing or quoting is applied, and they are only expanded as a
  template if the variable is named `*_TEMPLATE_FILE`.
- `fileenv` never logs secrets: file contents, template contents, defaults and
  expanded values never appear in its output. Error messages name the affected
  variables and may include file paths and configured suffixes, which are not
  secret.

## Migrating from v1

- `FILEENV_SUFFIX` was renamed to `FILEENV_FILE_SUFFIX`. If `FILEENV_SUFFIX`
  is still set, fileenv exits with an error instead of silently ignoring it.
- Variables ending in `_TEMPLATE` are now expanded and removed. If your
  environment already contains such a variable that is not meant for fileenv,
  add it to `FILEENV_EXCLUDE` or choose a different `FILEENV_TEMPLATE_SUFFIX`.
- The Go module path is now `github.com/skriptfabrik/fileenv/v2`, and Docker
  images are tagged `:2`.

## Security considerations

- No shell, no dynamic linking, no third-party Go dependencies (stdlib only) —
  minimal supply-chain and attack surface.
- Runs as whatever user the container is configured with; use the `:nonroot`
  distroless variant (as shown above) unless you have a specific reason not to.
- Secrets only ever exist in the target process's environment, not on disk
  beyond the original secret file, and not in any log output.

## Development

Requirements: Go 1.27+, Docker with Buildx (for multi-arch image builds).

```sh
git clone https://github.com/skriptfabrik/fileenv.git
cd fileenv
go build -o fileenv .
go vet ./...
go test ./...
./fileenv --version
```

Local multi-arch image build (no push):

```sh
docker buildx build --platform linux/amd64,linux/arm64,linux/arm/v7 -t fileenv:dev .
```

### Project layout

```
.
├── main.go                      # the entire implementation
├── main_test.go                 # unit tests
├── go.mod
├── Dockerfile                   # multi-arch, distroless runtime
├── .goreleaser.yml              # GoReleaser config (binaries, archives, checksums)
└── .github/workflows/
    ├── ci.yml                   # checks, tests, build, Docker build & GoReleaser snapshot on push/PR
    └── release.yml              # GoReleaser + Docker images on GitHub Release
```

## Releasing

Releases are fully automated via GitHub Actions and triggered by publishing a
GitHub Release with a semantic-versioning tag (`vX.Y.Z`, e.g. `v2.0.0`):

1. Create and publish a release for tag `v2.0.0` on GitHub (this can be a new
   tag or an existing one).
2. `.github/workflows/release.yml` then, in parallel:
   - runs [GoReleaser](https://goreleaser.com/) (configured in
     `.goreleaser.yml`), which builds static binaries for Linux (amd64, arm64,
     armv7) and macOS (amd64, arm64), packages them as `.tar.gz`, generates
     `checksums.txt`, and uploads everything to the release, and
   - builds a multi-arch (`linux/amd64`, `linux/arm64`, `linux/arm/v7`)
     Docker image and pushes it to both `ghcr.io/skriptfabrik/fileenv` and
     `skriptfabrik/fileenv` on Docker Hub, tagged `2.0.0`, `2.0`, `2`, and
     `latest`.

To catch configuration errors before a release, CI runs `goreleaser check`
and `goreleaser release --snapshot --clean` on pushes to `main` and on pull
requests. The same can be done locally (output goes to `dist/`, which is
git-ignored):

```sh
goreleaser check
goreleaser release --snapshot --clean
```

Required repository secrets for the Docker Hub push (GHCR authenticates with
the built-in `GITHUB_TOKEN`, no extra secret needed):

| Secret               | Description                                                              |
| -------------------- | ------------------------------------------------------------------------ |
| `DOCKERHUB_USERNAME` | Docker Hub username or org                                               |
| `DOCKERHUB_TOKEN`    | Docker Hub access token (Account Settings → Security → New Access Token) |

## Contributing

Issues and pull requests are welcome. Given the intentionally small scope of
this tool, please open an issue to discuss larger changes before submitting a
PR.

## License

[MIT](LICENSE)
