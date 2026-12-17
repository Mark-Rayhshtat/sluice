# Sluice

[![CI](https://github.com/Mark-Rayhshtat/sluice/actions/workflows/ci.yml/badge.svg)](https://github.com/Mark-Rayhshtat/sluice/actions/workflows/ci.yml)

Sluice gives your laptop **short-lived, allow-listed access to private endpoints in an AWS VPC**: a private EKS API server, an RDS database, anything your VPC can reach. You do not need a bastion host, a VPN or SSH.

A session runs one AWS Lambda MicroVM inside your VPC. The `sluice` CLI on your laptop serves a local proxy. Traffic to destinations on your allow list goes through the MicroVM. Everything else goes out directly from your laptop, as it does without a proxy. The session ends on Ctrl-C, or by itself after a time limit.

```
kubectl / helm / terraform / aws / psql
        │   HTTPS_PROXY=http://127.0.0.1:1080      (or a local forward, e.g. 127.0.0.1:25432)
        ▼
sluice on your laptop ── allow-listed ──► WebSocket over TLS ──► Lambda MicroVM ──► private EKS / RDS
        └─────────────── everything else ─► direct, as without a proxy
```

## Why Sluice

- **Nothing to run all day.** A session is one MicroVM that starts in a few seconds and is terminated when you finish. There is no bastion to patch or pay for.
- **Your tools stay unchanged.** `kubectl`, `helm`, `terraform`, the AWS CLI and `psql` work through a standard proxy setting. No VPN client, no kubeconfig edits.
- **Allow list on both ends.** The CLI and the agent in the MicroVM each check every destination against the same list.
- **Your own identity.** The tunnel only carries TCP. You still log in to the cluster or the database as yourself. The MicroVM's IAM role can only write its own logs.
- **Open and auditable.** Apache-2.0, a small Go code base, signed releases.

## Supported platforms

| OS | amd64 | arm64 |
|---|---|---|
| macOS | yes | yes (Apple silicon) |
| Linux | yes | yes |

Windows is not supported.

## Install

**Quick install** (macOS and Linux). The script checks the SHA-256 of the download and does not use `sudo`:

```bash
curl -fsSL https://raw.githubusercontent.com/Mark-Rayhshtat/sluice/main/install.sh | sh
sluice version
```

It installs to `/usr/local/bin` if you can write there, otherwise to `~/.local/bin`. Set `SLUICE_VERSION=v0.1.0` to pin a version or `SLUICE_INSTALL_DIR` to choose the folder. Read the script first if you prefer: it is short.

**Manual download and verification.** Every release carries `checksums.txt`, a keyless [cosign](https://github.com/sigstore/cosign) signature of it (`checksums.txt.sigstore.json`) and GitHub build provenance. Download the archive for your platform from the [releases page](https://github.com/Mark-Rayhshtat/sluice/releases), then:

```bash
# 1. The checksums file was signed by this repository's release workflow
cosign verify-blob \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/Mark-Rayhshtat/sluice/\.github/workflows/release\.yml@refs/tags/v.*$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt

# 2. The archive matches the signed checksums (use sha256sum -c on Linux)
grep sluice_0.1.0_darwin_arm64.tar.gz checksums.txt | shasum -a 256 -c -

# 3. Optional: the archive was built by that workflow (GitHub CLI)
gh attestation verify sluice_0.1.0_darwin_arm64.tar.gz --repo Mark-Rayhshtat/sluice

tar -xzf sluice_0.1.0_darwin_arm64.tar.gz sluice
```

The binaries are **not signed or notarized by Apple**. A file downloaded with `curl` or `install.sh` runs normally. A file downloaded in a browser is quarantined by macOS Gatekeeper; clear it after you verified the checksum:

```bash
xattr -d com.apple.quarantine ./sluice
```

**Build from source** (Go 1.24 or later):

```bash
git clone https://github.com/Mark-Rayhshtat/sluice.git
cd sluice/cli
go build -o sluice .
```

## Quick start

You need AWS credentials in your terminal (`AWS_PROFILE`, SSO or environment variables). One person, the **administrator**, prepares an account and region once. After that, every **user** can open sessions.

**Administrator**, once per account and region (details in the [administrator guide](docs/administrator-guide.md)):

```bash
curl -fsSL https://raw.githubusercontent.com/Mark-Rayhshtat/sluice/main/cli/sluice.example.yaml -o sluice.yaml
# edit sluice.yaml: set init.network (VPC and subnets) and your allow list
sluice iam-policy admin                  # the IAM policy you need to run init and destroy
sluice init                              # find or create the AWS resources, asking before each one
```

Then allow the security group `sgr-sluice-agent` into the security group of each destination (the EKS cluster on 443, the database on 5432) and give users the output of `sluice iam-policy user`.

**User** (details in the [user guide](docs/user-guide.md)):

```bash
sluice up                                # terminal 1: starts the MicroVM and the local proxy
```

```bash
export HTTPS_PROXY=http://127.0.0.1:1080 # terminal 2
kubectl get ns
terraform plan
```

End the session with Ctrl-C in terminal 1, then `unset HTTPS_PROXY`.

## Documentation

| Document | For |
|---|---|
| [User guide](docs/user-guide.md) | Opening a session and using your tools |
| [Administrator guide](docs/administrator-guide.md) | Setting up and removing the AWS resources, IAM, security groups, teams, costs |
| [Configuration reference](docs/configuration.md) | Every key of `sluice.yaml` and every command |
| [Architecture](docs/architecture.md) | How the CLI, the agent and the tunnel work |
| [Security](docs/security.md) | What Sluice protects, what it does not, and how releases are secured |
| [Troubleshooting](docs/troubleshooting.md) | Symptoms and fixes |
| [Releasing](docs/releasing.md) | For maintainers: publishing a release |
| [Contributing](CONTRIBUTING.md) | Building, testing and sending changes |

## Costs

Sluice itself is free. You pay AWS for what a session uses: the Lambda MicroVM while it runs or is suspended, CloudWatch Logs, a small S3 object for the agent artifact, and network traffic in your VPC. A session is one MicroVM and ends at `max_duration` (default 30 minutes) even if you forget it. See the AWS pricing page for Lambda MicroVMs for current prices.

## Status and limitations

Sluice is pre-1.0 (`v0.x`): commands and the `sluice.yaml` format may still change between minor versions.

- Lambda MicroVMs are available only in some AWS regions. Check the AWS documentation for your region.
- The proxy listens on `127.0.0.1` without authentication: any process on your laptop can use it while a session runs.
- Sessions are shared within an image. See [Security](docs/security.md#sessions-are-shared-within-an-image) before you give several teams the same image.
- The local proxy is verified on macOS and Linux only.

## Contributing and security

Bug reports and pull requests are welcome; see [CONTRIBUTING.md](CONTRIBUTING.md). To report a vulnerability, follow [SECURITY.md](SECURITY.md) and do not open a public issue.

## License

Apache-2.0. See [LICENSE](LICENSE).
