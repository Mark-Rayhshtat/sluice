# Troubleshooting

Start with `sluice status` and the log of `sluice up`. Run `sluice up -v` to also see every connection that goes direct.

## Symptoms

| Symptom | Likely cause and fix |
|---|---|
| Every tool fails with `connection refused` | `HTTPS_PROXY` is still set but `sluice up` is not running. Run `unset HTTPS_PROXY`, or start `sluice up`. |
| `kubectl`, `psql` or another tool hangs, then times out | The destination's security group does not allow `sgr-sluice-agent`, or the destination is not on the `allow:` list. Check both. With `sluice up -v`, a line `direct host:port (not in the allow list)` for your private destination means it is missing from the list. |
| `Failed to connect to proxy URL "http://socks5://..."` | You used `socks5://` with a tool that runs the AWS CLI (for example `kubectl` with an EKS login). Use `export HTTPS_PROXY=http://127.0.0.1:1080`. |
| `sluice up` says a session is still RUNNING | A previous `sluice up` was killed. Run `sluice down`, then `sluice up`. |
| `sluice up` log: `refused host:port: not in the allow list` | The destination matched no rule and `unlisted: deny` is set, or it resolved partly outside a `cidr` rule. Add or fix the rule. |
| Tunnel error `HTTP 403` or `target not allowed` | The agent refused the target: its list is the one sent when the session started. Add the destination to `allow:` and start a new session. |
| `psql: server closed the connection unexpectedly` through a forward | The target is not on the `allow:` list, or the database security group does not allow `sgr-sluice-agent`. |
| `psql` fails with `verify-full` | Not supported through a forward, because the certificate names the database host. Use `sslmode=require`. |
| `terraform` provider cannot reach the cluster | Export `HTTPS_PROXY=http://127.0.0.1:1080` for the whole `terraform` run, and make sure the cluster endpoint is on the list. |
| `sluice init` asks to create things you expected to exist | The default names do not match. Set the names under `init:`, or run `sluice init -dry-run` to see what it looks for. |
| `init` waits a long time at "network connector" | Normal: creating the connector takes about 5 minutes, deleting it a few minutes. |
| `sluice up` fails with an access error | Your role lacks the user policy. Ask your administrator for `sluice iam-policy user`. |
| `session: missing` or "no session section" | Run `sluice init`, or ask for a `sluice.yaml` that has the `session:` section. |
| Port `1080` or a forward port is in use | Another program uses it. Use `sluice up -listen 127.0.0.1:1081`, or change the forward's `listen`. |

## Check the setup

```bash
sluice status                 # recorded session and MicroVM state
sluice init -dry-run          # what exists and what would be created
aws logs tail /aws/lambda-microvms/sluice-agent --since 15m
```

The agent logs `refused target …` lines when its allow list rejects a destination.

## Clean up after a crash

```bash
sluice down                   # terminates the recorded session
unset HTTPS_PROXY
```

If `sluice down` cannot find a record but a MicroVM is still running, terminate it with the AWS CLI:

```bash
aws lambda-microvms list-microvms --region us-east-1 | jq .
aws lambda-microvms terminate-microvm --region us-east-1 --microvm-identifier <microvm-id>
```

## Report a problem

Open an issue with the output of `sluice version`, the failing command, and the relevant log lines. Redact account IDs, VPC and subnet IDs and ARNs. Never include authentication tokens or passwords. For security problems, see [SECURITY.md](../SECURITY.md).
