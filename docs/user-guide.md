# User guide

This guide is for people who open Sluice sessions to reach private endpoints. If your account is not set up yet, ask your administrator or read the [administrator guide](administrator-guide.md).

## Before you start

You need:

- the `sluice` binary ([install](../README.md#install));
- AWS credentials in your terminal: `AWS_PROFILE`, AWS SSO or environment variables, for the account and region where Sluice is set up;
- the IAM policy for users attached to your role (the administrator prints it with `sluice iam-policy user`);
- a `sluice.yaml` from your administrator.

`sluice.yaml` holds account-specific names (account ID, VPC, ARNs). Share it only over private channels and never commit it to a public repository.

## Get your session settings

The `session:` section of `sluice.yaml` tells `sluice up` which image and network connector to use. Your administrator can send you a file that already has it. If it is missing, run:

```bash
sluice init
```

With the user policy, `init` only looks up the shared resources and writes the `session:` section. If it offers to **create** something, answer `n`: that means the administrator has not finished the setup. Run `sluice init -dry-run` to see what it finds without changing anything.

## Open a session

In the first terminal:

```bash
sluice up
```

```
starting microvm: image arn:aws:lambda:us-east-1:111122223333:microvm-image:sluice-agent, max duration 30m0s
microvm microvm-… RUNNING after 4.5s
listening on 127.0.0.1:1080 (SOCKS5 and HTTP proxy), allow list: *.gr7.us-east-1.eks.amazonaws.com:443
ready: export HTTPS_PROXY=http://127.0.0.1:1080 (socks5://127.0.0.1:1080 works too); the session ends at 13:13:44; Ctrl-C ends it now
```

Leave it running. In a second terminal:

```bash
export HTTPS_PROXY=http://127.0.0.1:1080
kubectl get ns
helm list -A
terraform plan
aws sts get-caller-identity
```

The log of `sluice up` shows where each connection went:

| Log line | Meaning |
|---|---|
| `tunnel host:port: host rule` | The destination is on the allow list and goes through the MicroVM. |
| `direct host:port (not in the allow list)` | It goes straight from your laptop (only shown with `-v`). |
| `refused host:port: …` | It was refused, for example with `unlisted: deny`. |

## Databases and tools that ignore proxies

`psql`, database drivers and the `postgresql` Terraform provider do not read `HTTPS_PROXY`. Use a local forward from the `forward:` section of `sluice.yaml`:

```yaml
forward:
  - listen: 127.0.0.1:25432
    target: mydb.abcdefghij.us-east-1.rds.amazonaws.com:5432
```

While `sluice up` runs, connect to the local port:

```bash
psql "host=127.0.0.1 port=25432 dbname=postgres user=postgres sslmode=require"
```

The target must also be on the `allow:` list. `sslmode=verify-full` does not work through a forward, because the certificate names the database host, not `127.0.0.1`. Use `sslmode=require`. The password is the database's own; Sluice never sees it.

## End the session

Press Ctrl-C in the terminal where `sluice up` runs. It terminates the MicroVM. Then:

```bash
unset HTTPS_PROXY
```

If you leave `HTTPS_PROXY` set while Sluice is not running, every tool in that terminal fails with `connection refused`.

The session also ends by itself after `max_duration` (default 30 minutes). While you are idle, AWS suspends the MicroVM after `idle_suspend` (default 5 minutes) and resumes it when you send traffic again.

## Other commands

| Command | What it does |
|---|---|
| `sluice status` | Shows the recorded session, when it ends, and the MicroVM state. |
| `sluice down` | Ends the recorded session. Use it if `sluice up` was killed or from another terminal. |
| `sluice up -v` | Also logs every connection that goes direct. |
| `sluice version` | Prints the version of your build. |
| `sluice help`, `sluice <command> -h` | Show usage and the flags of a command. |

## Use `http://`, not `socks5://`

`HTTPS_PROXY=socks5://127.0.0.1:1080` also works, but not for every tool. The AWS CLI cannot use a SOCKS proxy, and `kubectl` runs `aws eks get-token` for EKS login, which inherits the variable. With `http://` everything works, and TLS still runs end to end from your tool to the server.

## If something goes wrong

See [Troubleshooting](troubleshooting.md). The two most common causes are a destination missing from `allow:` and a destination security group that does not allow `sgr-sluice-agent`.
