# Administrator guide

This guide is for the person who sets up Sluice in an AWS account and region, and removes it again. You do this once per account and region. All users share the resources.

## What `sluice init` creates

`init` finds each resource by name and creates the ones that are missing, asking before every creation. Answer `a` once to create all the rest without asking again.

| Resource | Default name | Purpose |
|---|---|---|
| S3 bucket | `s3-sluice-artifacts-<account>-<region>` | Holds the agent code artifact. Private, encrypted (SSE-S3), versioned. |
| CloudWatch log group | `/aws/lambda-microvms/sluice-agent` | Agent and image-build logs. 7 days retention. |
| IAM build role | `role-sluice-lambdavm-build` | Lets Lambda read the artifact and write build logs. |
| IAM execution role | `role-sluice-lambdavm-exec` | Identity of the MicroVM. It may only write its own logs. |
| IAM connector operator role | `role-sluice-lambdavm-connector` | Lets Lambda create the connector's network interfaces (AWS managed policy `AWSLambdaNetworkConnectorOperatorPolicy`). |
| Security group | `sgr-sluice-agent` | Attached to the MicroVM's network interfaces. No inbound rules; all outbound. |
| Network connector | `nc-sluice-agent` | Gives the MicroVM a network path into your VPC subnets. |
| MicroVM image | `sluice-agent` | Built by AWS from the agent that is embedded in the `sluice` binary. |

Every resource carries these tags: `managed-by=sluice`, `sluice:component`, `sluice:version`, `sluice:created-at`. You can add your own tags and override every name under `init:` (see the [configuration reference](configuration.md#init)).

The image build happens in AWS from a Dockerfile and Go sources, so you need neither Docker nor a Go toolchain for Linux on your laptop.

## Step by step

### 1. Prepare `sluice.yaml`

```bash
curl -fsSL https://raw.githubusercontent.com/Mark-Rayhshtat/sluice/main/cli/sluice.example.yaml -o sluice.yaml
```

The release archives also contain it as `sluice.example.yaml`. Set at least `init.network` (a VPC and its private subnets) and the `allow:` list. Choose subnets that can route to the destinations. Two subnets in different availability zones give the connector redundancy.

```yaml
allow:
  - host: "*.gr7.us-east-1.eks.amazonaws.com"
    port: 443
  - host: mydb.abcdefghij.us-east-1.rds.amazonaws.com
    port: 5432

init:
  network:
    vpc_id: vpc-0123456789abcdef0
    subnets: [subnet-0123456789abcdef0, subnet-0fedcba9876543210]
```

### 2. Get the IAM policy you need

```bash
sluice iam-policy admin > sluice-admin-policy.json
```

Attach it to the role you use to run `init` and `destroy`. Review it first: it lists the exact actions and, where AWS supports it, limits deletes to resources tagged `managed-by=sluice`. The names in the policy come from the `init:` section, so print it from the same `sluice.yaml`.

### 3. Look before you create

```bash
sluice init -dry-run
```

This prints what is found and what would be created. It changes nothing.

### 4. Create the resources

```bash
sluice init
```

Creating the network connector takes about 5 minutes, because AWS creates network interfaces in your subnets. Building the image takes 1 to 2 minutes. At the end, `init` writes the `session:` section of `sluice.yaml`. A second run changes nothing and says so.

Resources that already exist but were not created by Sluice (for example a bucket with the default name) are used as they are, with a warning that they are not tagged `managed-by=sluice`. `destroy` will keep them.

### 5. Let the MicroVM reach your destinations

`init` does not edit security groups that belong to your destinations. In each destination's security group, allow inbound traffic **from the security group `sgr-sluice-agent`**:

| Destination | Port | Security group to change |
|---|---|---|
| EKS API server (private endpoint) | TCP 443 | the cluster security group |
| RDS or Aurora | the database port, e.g. 5432 | the database security group |

```bash
SG=$(aws ec2 describe-security-groups \
  --filters Name=group-name,Values=sgr-sluice-agent Name=vpc-id,Values=vpc-0123456789abcdef0 \
  --query 'SecurityGroups[0].GroupId' --output text)

aws ec2 authorize-security-group-ingress \
  --group-id <destination-security-group-id> \
  --protocol tcp --port 443 --source-group "$SG"
```

For EKS, the cluster must have private endpoint access enabled. Each user still needs their own access to the cluster, for example an EKS access entry for their IAM role. Sluice does not grant any Kubernetes permissions.

### 6. Give users their policy

```bash
sluice iam-policy user > sluice-user-policy.json
```

The user policy lets a person run, inspect and terminate MicroVMs of this image, pass the execution role to Lambda, and look up the shared resources. Send users the `sluice.yaml` (it now has the `session:` section) over a private channel.

## Teams and isolation

Lambda checks MicroVM permissions against the **image**, not against the individual MicroVM, and a MicroVM cannot be tagged. Anyone with the user policy for an image can open or end any session started from it.

To separate teams, run `init` once per team with different `image`, `security_group` and `network_connector` names, and give each team the user policy printed for its own `sluice.yaml`. See [Security](security.md#sessions-are-shared-within-an-image).

## Updating the agent

The agent is embedded in the `sluice` binary. After you upgrade `sluice`, publish a new image version:

```bash
sluice init -rebuild-image
```

Users keep working: `sluice up` starts the latest active image version unless `image_version` is set in `session:`.

## Several regions or accounts

Set `init.region` and `init.profile`, or leave them out and use your terminal's AWS configuration. Keep one `sluice.yaml` per account and region. Resource names do not clash across regions, but the connector and security group belong to one VPC.

## Costs

You pay AWS for: the MicroVM while a session runs or is suspended, CloudWatch Logs, a small S3 object for the artifact, and network traffic in your VPC. The IAM roles, the security group and the connector configuration are free. The default `max_duration` of 30 minutes caps a forgotten session. See the AWS pricing page for Lambda MicroVMs for current prices.

## Remove everything

```bash
sluice destroy -dry-run
sluice destroy
```

`destroy` deletes only resources tagged `managed-by=sluice`, and lists the others as `kept`. It refuses to run while a MicroVM of the image is still running. It also removes the deleted resources from the `session:` section of `sluice.yaml` and keeps a `sluice.yaml.bak`. Deleting the network connector takes a few minutes, because AWS removes its network interfaces first.
