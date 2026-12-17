# Configuration reference

Sluice reads one YAML file, `sluice.yaml`, from the current directory. Use `-config path` to choose another file. `cli/sluice.example.yaml` is a complete, commented example with placeholder values.

`sluice.yaml` holds account-specific names. Keep it out of public repositories; the repository's `.gitignore` already excludes it.

| Section | Read by | Purpose |
|---|---|---|
| [`allow`](#allow) | `up` | Destinations that may use the tunnel. Required. |
| [`unlisted`](#unlisted) | `up` | What happens to every other destination. |
| [`forward`](#forward) | `up` | Local TCP forwards for tools that cannot use a proxy. |
| [`init`](#init) | `init`, `destroy`, `iam-policy` | What to find or create in AWS. |
| [`session`](#session) | `up`, `down`, `status` | What `sluice up` starts. Written by `init`. |

## allow

A list of rules. The key is required: write `allow: []` to deny every destination. Each rule sets exactly one of `host` or `cidr`, and optionally `port`.

```yaml
allow:
  - host: "*.gr7.us-east-1.eks.amazonaws.com"
    port: 443
  - host: mydb.abcdefghij.us-east-1.rds.amazonaws.com
    port: 5432
  - cidr: 10.20.0.0/16
    port: 443
```

| Key | Meaning |
|---|---|
| `host` | An exact name, or `*.suffix` which matches subdomains only (not `suffix` itself). Any other use of `*` is rejected. For host rules, the name is resolved inside the VPC by the agent, so private DNS names work. |
| `cidr` | An address range. The CLI resolves the destination and requires **every** resolved address to be inside the range. |
| `port` | One port, 1 to 65535. Omitted or `0` means any port. |

The CLI checks each destination against this list, and the agent in the MicroVM checks it again against the same list, which it receives when the session starts. The list must fit into the run-hook payload limit; `sluice up` reports an error if it does not.

## unlisted

What happens to a destination that matches no `allow` rule.

| Value | Meaning |
|---|---|
| `direct` (default) | The CLI connects directly from your laptop, as without a proxy. This keeps AWS STS and SSO, the Terraform registry, GitHub and similar services working. |
| `deny` | The CLI refuses the connection. |

A name that resolves partly inside a `cidr` rule and partly outside is always refused, in both modes. Forwards never go direct.

## forward

Local TCP listeners that tunnel to one target, for tools that cannot use a proxy (`psql`, database drivers, the `postgresql` Terraform provider).

```yaml
forward:
  - listen: 127.0.0.1:25432
    target: mydb.abcdefghij.us-east-1.rds.amazonaws.com:5432
```

| Key | Meaning |
|---|---|
| `listen` | A loopback address and port. Non-loopback addresses are rejected. |
| `target` | `host:port`. It must match an `allow` rule. |

You can add forwards on the command line with `sluice up -forward LISTEN=HOST:PORT` (repeatable).

## init

Read by `init`, `destroy` and `iam-policy`. Only `network` is required for `init`; every name has a default.

```yaml
init:
  # region: us-east-1
  # profile: admin
  network:
    vpc_id: vpc-0123456789abcdef0
    subnets:
      - subnet-0123456789abcdef0
      - subnet-0fedcba9876543210
  # artifacts_bucket: s3-sluice-artifacts-<account>-<region>
  # build_role: role-sluice-lambdavm-build
  # execution_role: role-sluice-lambdavm-exec
  # connector_operator_role: role-sluice-lambdavm-connector
  # image: sluice-agent
  # security_group: sgr-sluice-agent
  # network_connector: nc-sluice-agent
  # log_group: /aws/lambda-microvms/sluice-agent
  # tags:
  #   team: platform
```

| Key | Default | Meaning |
|---|---|---|
| `region` | the terminal's AWS configuration | Region to use. |
| `profile` | the standard credential chain | AWS profile to use. |
| `network.vpc_id` | none (required) | VPC for the security group and the connector. |
| `network.subnets` | none (required) | Subnets the connector uses. They must belong to `vpc_id`. |
| `artifacts_bucket` | `s3-sluice-artifacts-<account>-<region>` | Bucket for the agent artifact. |
| `build_role` | `role-sluice-lambdavm-build` | Role used to build the image. |
| `execution_role` | `role-sluice-lambdavm-exec` | Identity of the MicroVM. |
| `connector_operator_role` | `role-sluice-lambdavm-connector` | Role used to create the connector's network interfaces. |
| `image` | `sluice-agent` | Name of the MicroVM image. |
| `security_group` | `sgr-sluice-agent` | Security group for the connector. |
| `network_connector` | `nc-sluice-agent` | Name of the network connector. |
| `log_group` | `/aws/lambda-microvms/sluice-agent` | CloudWatch log group. |
| `tags` | none | Extra tags. Keys `managed-by`, `Name`, `sluice:*` and `aws:*` are reserved and rejected. |

Default tags on every created resource: `managed-by=sluice`, `sluice:component`, `sluice:version`, `sluice:created-at`.

## session

What `sluice up` starts. `init` writes this section; edit it by hand if you need to. Only `region` and `image` are required.

```yaml
session:
  region: us-east-1
  # profile: my-profile
  image: arn:aws:lambda:us-east-1:111122223333:microvm-image:sluice-agent
  # image_version: "1.0"
  # execution_role: arn:aws:iam::111122223333:role/role-sluice-lambdavm-exec
  network_connectors:
    - arn:aws:lambda:us-east-1:111122223333:network-connector:nc-00000000-0000-0000-0000-000000000000
  max_duration: 30m
  idle_suspend: 5m
  suspended_timeout: 10m
```

| Key | Default | Meaning |
|---|---|---|
| `region` | none (required) | Region of the image. |
| `profile` | the standard credential chain | AWS profile to use. |
| `image` | none (required) | Image ARN or name. |
| `image_version` | latest active version | Pin an image version. |
| `execution_role` | none | Role ARN the MicroVM runs as (CloudWatch logs). |
| `network_connectors` | none | Connector ARNs that give the MicroVM its route into the VPC. |
| `agent_port` | `8080` | Port the agent listens on inside the MicroVM. |
| `max_duration` | `30m` | Hard end of the session, 1 minute to 8 hours. |
| `idle_suspend` | `5m` | Idle time before AWS suspends the MicroVM. |
| `suspended_timeout` | `10m` | Suspended time before AWS terminates it. |

## Commands

| Command | Purpose |
|---|---|
| `sluice init [-config F] [-yes] [-dry-run] [-rebuild-image] [-agent-src DIR]` | Find or create the AWS resources and write `session:`. `-yes` creates without asking, `-dry-run` changes nothing, `-rebuild-image` publishes a new image version, `-agent-src` builds the image from a source directory (development). |
| `sluice destroy [-config F] [-yes] [-dry-run]` | Delete the resources `init` created. |
| `sluice iam-policy [-config F] [-account ID] [-region R] admin\|user` | Print the IAM policy for administrators or users. |
| `sluice up [-config F] [-listen ADDR] [-forward LISTEN=HOST:PORT]... [-v]` | Start a session. `-listen` defaults to `127.0.0.1:1080`. |
| `sluice down` | End the recorded session. |
| `sluice status` | Show the recorded session and the MicroVM state. |
| `sluice version` | Print the version of this build. |
| `sluice help`, `sluice <command> -h` | Usage and flags. |

## Files and environment

| Item | Meaning |
|---|---|
| `~/.sluice/session.json` | The record of the running session (mode 0600). It holds the MicroVM ID and endpoint, never an authentication token. Set `SLUICE_STATE_DIR` to use another directory. |
| `sluice.yaml.bak` | The previous file, written when `init` or `destroy` changes `sluice.yaml`. |
| Standard AWS variables | `AWS_PROFILE`, `AWS_REGION`, SSO and credential variables are used as usual. |
