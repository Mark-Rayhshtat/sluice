# sluice-agent

`sluice-agent` is the remote end of [Sluice](../README.md). It runs inside an AWS Lambda MicroVM in your VPC, accepts WebSocket connections from the `sluice` CLI, and relays each one to a TCP target that is on the session's allow list.

You normally do not build it by hand. `sluice init` builds the MicroVM image in AWS from a copy of this folder that is embedded in the CLI (`cli/setup/agent.zip`). This page is for people who work on the agent.

## What it serves

HTTP on `$SLUICE_PORT` (default `8080`):

| Route | Purpose |
|---|---|
| `/ws?target=host:port` | WebSocket tunnel to one TCP target. Refused with HTTP 403 or a close frame if the target is not on the allow list. |
| `/aws/lambda-microvms/runtime/v1/run` | Lifecycle hook. Lambda calls it when the MicroVM starts, with the payload that `sluice up` passes: `{"allow": ["host:port", "*.suffix:port", "cidr:port"]}`. The agent keeps this list for the whole session. |
| `/aws/lambda-microvms/runtime/v1/ready`, `.../validate` | Lifecycle hooks; they answer 200. |
| `/healthz`, `/version`, `/` | Health, version and a plain banner. |

Until the `/run` hook has loaded a list, the agent denies every target. The list can be loaded once; a second payload is rejected. Authentication of the callers is done by the Lambda MicroVM endpoint, which requires a valid token before a request reaches the agent. The agent makes no AWS API calls.

## Layout

| File | Purpose |
|---|---|
| `main.go` | The HTTP server, the routes and the WebSocket tunnel. |
| `hook.go` | The `/run` hook and the policy store. |
| `allow.go` | The allow list: exact names, `*.suffix` wildcards and CIDR ranges, port 0 for any port. |
| `*_test.go` | Unit tests. They are not part of the image. |
| `Dockerfile` | Two stages. `build` compiles a static `linux/arm64` binary. `runtime` copies only the binary onto the Lambda MicroVM base image (`public.ecr.aws/lambda/microvms:al2023-minimal`) and runs it as a non-root user (UID 1001). |
| `.dockerignore` | An allow-list: only the Dockerfile, `go.mod`, `go.sum` and the Go sources enter the build context. |
| `go.mod`, `go.sum` | The Go module `sluice/agent` and the checksums of its one dependency, a WebSocket library. |

The set of files in the code artifact is defined in `cli/agentpack`: the Dockerfile, `.dockerignore`, `go.mod`, `go.sum` and every non-test `.go` file in this folder.

## Build and test

```bash
go vet ./...
go test -race ./...
```

The unit tests start the agent in-process and check the allow list, the tunnel to an allowed local target, and the refusal of a target that is not on the list.

Run it locally (no AWS needed) and send it a session policy:

```bash
SLUICE_PORT=18080 go run . &
curl -s -X POST localhost:18080/aws/lambda-microvms/runtime/v1/run \
  -H 'Content-Type: application/json' -d '{"allow":["127.0.0.1:22"]}'
curl -s localhost:18080/version
```

## After you change the agent

The CLI embeds the sources, so regenerate the embedded artifact and commit it. A test in `cli/setup` fails if it is stale:

```bash
cd ../cli && go generate ./setup
```

Then publish a new image version in a test account with `sluice init -rebuild-image`.

Image builds and MicroVM runs are billed. Terminate test MicroVMs when you are done.

## License

Apache-2.0.
