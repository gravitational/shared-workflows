# setup-terraform

Downloads a pinned Linux Terraform binary from `releases.hashicorp.com`,
verifies the archive against a SHA-256 checksum committed in
`checksums.sha256`, and prepends it to `GITHUB_PATH`. Fails closed if the
requested version/architecture does not have a committed checksum.

## Usage

Pin by full commit SHA:

```yaml
- name: Set up Terraform
  uses: gravitational/shared-workflows/.github/actions/setup-terraform@<COMMIT_SHA>
```

To request another pinned version listed in `checksums.sha256`:

```yaml
- name: Set up Terraform
  uses: gravitational/shared-workflows/.github/actions/setup-terraform@<COMMIT_SHA>
  with:
    version: "1.6.6"
```

## Adding or bumping a version

1. Review the Terraform release and fetch its `terraform_<version>_SHA256SUMS`
   file from `https://releases.hashicorp.com/terraform/<version>/`.
2. Add both `linux_amd64` and `linux_arm64` entries to `checksums.sha256`.
3. Update `inputs.version.default` in `action.yaml` if bumping the default.
