# Security policy

## Reporting a vulnerability

Please do not open a public issue for a security problem.

Report it privately with GitHub: open the **Security** tab of this repository and choose **Report a vulnerability**. Include:

- what you found and what an attacker could do with it;
- the version (`sluice version`) and your operating system;
- steps to reproduce, or a proof of concept.

Redact account IDs, VPC and subnet IDs and ARNs, and never include authentication tokens or passwords.

You can expect a first reply within a few working days. We will tell you when the problem is confirmed and when a fix is released, and we will credit you if you want.

## Supported versions

Sluice is pre-1.0. Only the latest `v0.x` release receives security fixes.

## Scope

In scope: the `sluice` CLI, `sluice-agent`, the IAM policies that `sluice iam-policy` prints, the install script and the release pipeline.

Out of scope: weaknesses of AWS services themselves, and problems that need an attacker who already controls your laptop or your AWS account. Note that the local proxy has no authentication by design; see [docs/security.md](docs/security.md).

## Verifying releases

Releases carry checksums, a keyless cosign signature and build provenance. The commands are in the [README](README.md#install).
