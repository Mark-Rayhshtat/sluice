# sluice CLI

The `sluice` command-line tool. For what Sluice is, how to install it and how to use it, start with the [main README](../README.md) and the [documentation](../docs/). This page is for people who work on the code.

## Build and test

You need Go 1.24 or later.

```bash
go build -o sluice .
go vet ./...
go test -race ./...
./sluice version
```

A release build sets the version with `-ldflags "-X main.version=v0.1.0"`; the release pipeline does this from the git tag. A local build prints `dev`.

To run `sluice` from any folder, build it into a directory on your `PATH`, for example `go build -o ~/go/bin/sluice .`.

## Packages

| Path | Responsibility |
|---|---|
| `main.go`, `cmd_*.go` | Command dispatch: `init`, `destroy`, `iam-policy`, `up`, `down`, `status`, `version`. |
| `policy/` | Parses `sluice.yaml` (`allow`, `unlisted`, `forward`), decides tunnel, direct or refuse, builds the run-hook payload. |
| `gate.go`, `proxy.go` | Turn a decision into a connection; one listener for HTTP proxy and SOCKS5. |
| `httpproxy/`, `socks5/` | The two proxy protocols. |
| `forward.go` | Local TCP forwards (tunnel only). |
| `agent/` | The WebSocket client to `sluice-agent`. |
| `session/` | Starts and stops the MicroVM, renews tokens, keeps `~/.sluice/session.json`. |
| `setup/` | `init`, `destroy` and the IAM policy generator. |
| `agentpack/` | Builds the agent code artifact (a reproducible zip). |

See [docs/architecture.md](../docs/architecture.md) for how they fit together.

## The embedded agent

`setup/agent.zip` is the code of `../agent`, embedded with `go:embed`. `sluice init` uploads it and AWS builds the image from it. After you change anything in `../agent`, regenerate it and commit it:

```bash
go generate ./setup
```

`TestEmbeddedAgentMatchesSources` fails if it is stale. To build an image from a working copy without regenerating, use `sluice init -rebuild-image -agent-src ../agent`.

## Local files

`sluice.yaml` holds real account IDs and is ignored by git. Copy `sluice.example.yaml` to start. Tests and examples must use placeholders such as `111122223333` and `vpc-0123456789abcdef0`.

## License

Apache-2.0
