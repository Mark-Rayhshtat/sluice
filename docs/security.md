# Security

This page says what Sluice protects, what it does not, and how releases are secured. To report a vulnerability, see [SECURITY.md](../SECURITY.md).

## What Sluice does

- Lets you reach destinations on an allow list that your laptop cannot reach directly, without a standing bastion or VPN.
- Checks every destination twice: in the CLI and again in the agent, against the same list.
- Ends the session on Ctrl-C, by `sluice down`, or at `max_duration`.

## What Sluice does not do

- It does not authenticate you to the destination. You still use your own Kubernetes token or database password.
- It does not encrypt beyond what your tool already does. TLS runs end to end from the tool to the server; the WebSocket adds a second TLS layer to the MicroVM.
- It does not stop other processes on your laptop from using the local proxy while a session runs (see below).

## Local proxy

The proxy and the forwards listen on `127.0.0.1` only and have no authentication. Any process running as any user on your laptop can send traffic through an open session, but only to destinations on the allow list. Keep the allow list small and close the session when you are done.

## Unlisted destinations

With `unlisted: direct` (the default), a destination that is not on the list is connected from your laptop, exactly as without a proxy. This does not widen what the tunnel can reach. A private destination missing from the list simply times out, because your laptop has no route to it. Use `unlisted: deny` if you prefer an explicit refusal.

A name that resolves partly inside a `cidr` rule and partly outside is refused, so the path cannot depend on which address happens to be returned.

## Authentication tokens

Each tunnel connection uses a short-lived MicroVM authentication token. The CLI renews it before it expires. The token is never printed, never logged and never written to `session.json`. Do not paste tokens into chat, tickets or scripts.

## Sessions are shared within an image

Lambda checks MicroVM permissions against the image, not against the individual MicroVM, and a MicroVM cannot be tagged. So anyone with the user policy for an image can start, inspect and terminate any session started from that image, and can request an authentication token for it.

To separate teams, use a different `image`, `security_group` and `network_connector` per team (set under `init:` and run `init` once per team), and give each team the user policy printed for its own configuration. The security group and the destination security groups decide what a session can reach; the allow list is a second layer.

## IAM

| Role | Permissions |
|---|---|
| Execution role (the MicroVM's identity) | Write its own CloudWatch logs only. The agent makes no AWS calls. |
| Build role | Read the artifact bucket and write build logs. Trust is limited to the Lambda service and this account. |
| Connector operator role | The AWS managed policy `AWSLambdaNetworkConnectorOperatorPolicy`. |

`sluice iam-policy admin` and `sluice iam-policy user` print least-privilege policies. Review them before you attach them. Deletes of the security group and the connector are limited to resources tagged `managed-by=sluice`. `lambda:PassNetworkConnector` has no resource type in IAM, so it cannot be limited to one connector.

## Network

`sgr-sluice-agent` has no inbound rules and all outbound. What a session can reach is decided by the security groups of the destinations: allow `sgr-sluice-agent` only on the ports you need, such as 443 to the EKS cluster and the database port to RDS.

## The agent image

The agent is built by AWS from a Dockerfile in two stages. The runtime image contains only the static binary and runs as a non-root user. The artifact embedded in the CLI is reproducible, and a test fails if it differs from the sources in `agent/`.

## Release integrity

Every release is built by GitHub Actions from a tag, not on a developer's machine:

- all third-party actions are pinned to a commit SHA and updated by Dependabot;
- `checksums.txt` lists the SHA-256 of every archive;
- `checksums.txt` is signed with cosign keyless signing (the signature names this repository's release workflow);
- GitHub build provenance is attached to the archives;
- the binaries are not signed or notarized by Apple. A file fetched with `curl` or `install.sh` is not quarantined by macOS; for a browser download, verify the checksum first and then clear the quarantine flag.

See the [README](../README.md#install) for the verification commands.

## Protect your configuration

`sluice.yaml` contains account IDs, VPC and subnet IDs and ARNs. They are not secrets, but they describe your network. Do not commit it to a public repository, and do not paste it into public issues; redact IDs first.
