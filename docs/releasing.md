# Releasing

This page is for maintainers. A release is made by pushing a tag. GitHub Actions does the rest.

## Make a release

1. Make sure `main` is green in CI.
2. Pick a version. While the tool is pre-1.0 use `v0.x.y`; GoReleaser marks a tag as a pre-release only when it has a suffix such as `-rc1`; a plain `v0.1.0` is a normal release. Push a `-rc` tag first to test the pipeline.
3. Tag and push:

   ```bash
   git tag -a v0.1.0 -m "v0.1.0"
   git push origin v0.1.0
   ```

4. Watch the **Release** workflow. It:
   1. runs `go vet` and `go test -race` for the CLI and the agent;
   2. builds `linux` and `darwin` binaries for `amd64` and `arm64` with `CGO_ENABLED=0` and `-trimpath`, and injects the version with `-X main.version`;
   3. packs `sluice_<version>_<os>_<arch>.tar.gz` (binary, `LICENSE`, `README.md`, `sluice.example.yaml`);
   4. writes `checksums.txt` (SHA-256) and signs it with cosign, keyless, producing `checksums.txt.sigstore.json`;
   5. creates the GitHub release with a generated changelog and uploads the files;
   6. attests build provenance for the archives listed in `checksums.txt`.
5. Verify the published release with the commands in the [README](../README.md#install), and run `install.sh` on a clean machine.

If a release fails halfway, delete the release and the tag, fix the problem, and tag again:

```bash
gh release delete v0.1.0 --yes --cleanup-tag
```

## Before you tag: the embedded agent

The CLI embeds `cli/setup/agent.zip`, built from `agent/`. If you changed the agent, regenerate it, or the test `TestEmbeddedAgentMatchesSources` fails:

```bash
cd cli && go generate ./setup
```

## Try the release locally

Without publishing anything, with [GoReleaser](https://goreleaser.com/install/) v2:

```bash
goreleaser check
goreleaser build --snapshot --clean                          # four binaries in dist/
goreleaser release --snapshot --clean --skip=sign,publish    # archives and checksums.txt
```

`goreleaser` needs a git repository with a commit and an `origin` remote. The `CI` workflow also runs `goreleaser check` and a snapshot build on every pull request.

## Keeping the pipeline current

- All third-party actions in `.github/workflows` are pinned to a commit SHA, with the tag in a comment. Dependabot opens pull requests to update them, and the Go modules and the Dockerfile base images.
- GoReleaser is pinned to the `~> v2` range and `govulncheck` runs on every CI run.
- Review each Dependabot pull request: an action runs with the repository's token.

## Version numbers

The version is the tag. `sluice version` prints it, and `init` writes it to the `sluice:version` tag of the AWS resources it creates. A build that is not from a release prints `dev`.
