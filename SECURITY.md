# Security

## Reporting a vulnerability

Please report security issues privately through
[GitHub security advisories](https://github.com/openobserve/terraform-provider-openobserve/security/advisories/new)
rather than in a public issue.

## Verifying a release

Every release is signed with the OpenObserve provider key:

```
5844 D404 C08C D3AC E1AA  535B 0650 2F19 920B F5DB
```

This is the key the Terraform Registry serves for `openobserve/openobserve`,
and `terraform init` checks each download against it. (The OpenTofu registry
does not hold the key yet, so `tofu init` does not check the signature; verify
by hand or rely on a committed lock file there.) It is our own key: it is not a HashiCorp signing key, so a compromise of
HashiCorp's release keys does not let anyone sign a build of this provider.

To check a release by hand, in an empty directory and with `gh` and `jq`
installed, import the key from the Terraform Registry and verify the checksums
file and the archives:

```shell
curl -s https://registry.terraform.io/v1/providers/openobserve/openobserve/1.8.0/download/linux/amd64 \
  | jq -r '.signing_keys.gpg_public_keys[0].ascii_armor' | gpg --import
gh release download v1.8.0 -R openobserve/terraform-provider-openobserve
gpg --verify terraform-provider-openobserve_1.8.0_SHA256SUMS.sig \
             terraform-provider-openobserve_1.8.0_SHA256SUMS
shasum -a 256 -c terraform-provider-openobserve_1.8.0_SHA256SUMS
```

The signature must be good and made by the key above, and every archive must
match its checksum.

## Pinning

Pin the provider version and commit `.terraform.lock.hcl`. The lock file
records the checksums of the provider archives, so a later `terraform init`
refuses an archive that differs from the one you first installed.

```hcl
terraform {
  required_providers {
    openobserve = {
      source  = "openobserve/openobserve"
      version = "= 1.10.0"
    }
  }
}
```

## How releases are built

Releases are built and signed by GitHub Actions from a `v*` tag, and the
release job refuses a tag whose commit is not on `main`. The jobs that sign
(the release job and the manual checksum repair) run in the `release`
environment and use actions pinned to specific commits and an exact
GoReleaser version, with no shared build cache. The provider's Go
dependencies are pinned in `go.sum` and checked against the Go checksum
database.
