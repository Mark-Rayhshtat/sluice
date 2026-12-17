# Contributing

Thank you for your interest in Sluice. Bug reports, documentation fixes and pull requests are welcome.

## Layout

| Folder | Contents |
|---|---|
| `cli/` | The `sluice` command-line tool (Go module `sluice/cli`). |
| `agent/` | `sluice-agent`, the server that runs inside the Lambda MicroVM (Go module `sluice/agent`), with its Dockerfile and test scripts. |
| `docs/` | User and maintainer documentation. |
| `.github/` | CI and release workflows. |

## Build and test

You need Go 1.24 or later.

```bash
cd cli
go build -o sluice .
go vet ./...
go test -race ./...

cd ../agent
go vet ./...
go test -race ./...
```

Format with `gofmt`. CI runs `gofmt`, `go vet`, the tests (on Linux amd64, Linux arm64 and macOS) and `govulncheck`.

## Changing the agent

The CLI embeds the agent's sources as `cli/setup/agent.zip`. After you change anything in `agent/`, regenerate it and commit both:

```bash
cd cli && go generate ./setup
```

A test fails if the embedded artifact differs from `agent/`.

## Tests and AWS

Every test in this repository runs offline: none of them calls AWS or starts a MicroVM, so running the suite costs nothing.

## Pull requests

- Keep a change focused. Explain what it does and why.
- Add or update tests for behavior you change.
- Update the documentation in `docs/` and the README when a command, a flag or a `sluice.yaml` key changes.
- Do not commit `sluice.yaml` or anything with real account IDs, VPC or subnet IDs, ARNs, tokens or passwords. The `.gitignore` excludes `sluice.yaml`; examples must use placeholders such as `111122223333` and `vpc-0123456789abcdef0`.

## Security

Report vulnerabilities privately; see [SECURITY.md](SECURITY.md). Do not open a public issue for them.

## License

By contributing you agree that your contribution is licensed under the Apache License 2.0, the license of this project.
