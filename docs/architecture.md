# Architecture

Sluice has two programs: the `sluice` CLI on your laptop and `sluice-agent`, a small Go server that runs inside an AWS Lambda MicroVM in your VPC. The CLI contains a copy of the agent and uses it to build the MicroVM image.

```
 laptop                                              AWS account, your VPC
┌───────────────────────────────┐                ┌──────────────────────────────────────┐
│ kubectl / terraform / psql    │                │  Lambda MicroVM (sluice-agent)       │
│        │ HTTP proxy or SOCKS5 │  WebSocket     │      │ network connector             │
│        ▼                      │  over TLS      │      ▼                               │
│ sluice up ── allow? ── yes ───┼───────────────►│  private EKS API / RDS               │
│        └── no: direct         │                └──────────────────────────────────────┘
└───────────────────────────────┘
```

## A connection, step by step

1. A tool connects to `127.0.0.1:1080` (or to a local forward port).
2. The CLI looks at the first byte of the connection: `0x05` is SOCKS5, anything else is an HTTP proxy request (`CONNECT`, or a plain `http://` request).
3. The **gate** decides, using the `allow` rules and `unlisted`: **tunnel**, **direct** or **refuse**.
4. For **tunnel**, the CLI opens a WebSocket (`wss://<microvm-endpoint>/ws?target=host:port`) with a short-lived MicroVM authentication token, and copies bytes in both directions.
5. The agent checks the target against its allow list and dials it from inside the VPC, through the network connector. For `host` rules the name is resolved there, so private DNS works.
6. For **direct**, the CLI dials the destination from the laptop, to the same addresses it checked.

Each TCP connection has its own WebSocket. This needs no multiplexer, and a slow connection cannot block another. TLS runs end to end between your tool and the destination; the tunnel only carries bytes.

## The CLI

| Package | Responsibility |
|---|---|
| `main`, `cmd_*.go` | Command dispatch: `init`, `destroy`, `iam-policy`, `up`, `down`, `status`, `version`. |
| `policy` | Parses `sluice.yaml`; the allow rules, `unlisted`, forwards; the decision for a destination; the run-hook payload. |
| `gate.go` | Turns a decision into tunnel, direct or refuse, and logs it. |
| `proxy.go`, `httpproxy`, `socks5` | One listener for both proxy protocols. |
| `forward.go` | Local TCP forwards. They are tunnel-only. |
| `agent` | The WebSocket client to the agent. |
| `session` | Starts and stops the MicroVM, renews tokens, keeps the session record. |
| `setup` | `init`, `destroy`, IAM policy generation: find or create, tagging, waiting. |
| `agentpack` | Builds the agent code artifact (a reproducible zip) that is embedded in the binary. |

## The agent

`sluice-agent` serves HTTP on port 8080 inside the MicroVM:

| Route | Purpose |
|---|---|
| `/ws` | The tunnel. Refuses targets outside its allow list. |
| `/healthz`, `/version`, `/` | Health and version. |
| `/aws/lambda-microvms/runtime/v1/ready`, `.../validate` | MicroVM lifecycle hooks. |
| the `/run` hook | Receives the allow list when the session starts, from `sluice up`. |

The agent runs as a non-root user and makes no AWS calls. Its IAM role can only write logs.

## Session lifecycle

1. `sluice up` reads `session:` and calls `RunMicrovm` with the image, the network connectors, the durations and the allow list as the run-hook payload.
2. It waits until the MicroVM is `RUNNING`, then writes `~/.sluice/session.json`.
3. It serves the proxy and the forwards, and renews the authentication token before it expires.
4. On Ctrl-C, `sluice down`, or when the record is removed, it terminates the MicroVM. `sluice up` checks the record every 30 seconds, so `sluice down` from another terminal ends it too.
5. AWS suspends an idle MicroVM after `idle_suspend`, resumes it on traffic, and ends it at `max_duration`.

## init and destroy

`init` is find-or-create. For each resource it looks up the default or configured name, then creates it only if missing and you agree. Created resources get the `managed-by=sluice` tags. `destroy` is the reverse and deletes only tagged resources. Neither command keeps state of its own: AWS is the source of truth, so running them again is safe.

The image is built by AWS: `init` uploads the embedded artifact (the agent's `Dockerfile` and Go sources) to S3 and calls `CreateMicrovmImage`. The Dockerfile compiles the agent for `linux/arm64`, so the laptop needs no Docker.

## Why not a bastion, a VPN or SSM port forwarding

- A bastion runs and bills all the time and has to be patched.
- A VPN client changes your whole machine's routing, not just the traffic you choose.
- SSM port forwarding handles one port per session and needs a host to forward through.

A MicroVM exists only for the session, and the allow list decides what enters it.
