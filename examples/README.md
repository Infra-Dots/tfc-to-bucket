# Examples

Two things you need after moving state out of Terraform Cloud: somewhere to put it, and something to
run `terraform` now that TFC no longer does.

```
examples/
  workflows/terraform-matrix.yml   CI that discovers root modules and plans each one
  state-bucket/{aws,gcp,azure}     the bucket the state goes into
```

All three bucket modules are validated against `hashicorp/aws ~> 6`, `hashicorp/google ~> 7` and
`hashicorp/azurerm ~> 4`. Nothing here has been applied against a real cloud account.

## `workflows/terraform-matrix.yml`

TFC ran one plan per workspace. This does the same from GitHub Actions: a `discover` job finds every
directory containing `provider.tf` or `backend.tf` and emits them as a JSON array, and a matrix job
runs `fmt` → `init` → `validate` → `plan` in each, applying from `main` only.

Those two filenames are the point: a root module has a provider or a backend, while shared modules
under `modules/` have neither, so they are not planned on their own — they have no state of their
own either. After a `tfc-to-bucket --rewrite`, the `backend.tf`/`main.tf` files holding the new
backend blocks are exactly what this discovers.

To adopt it:

1. Copy it to `.github/workflows/` in your infrastructure repo.
2. Replace the `configure-aws-credentials` step with whatever your backend needs. The backend is read
   during `init`, so credentials must exist before it.
3. Pin every `uses:` to a commit SHA.
4. Create the `production` environment with required reviewers, or delete the apply step if you apply
   from somewhere else.

The `if: needs.discover.outputs.dirs != '[]'` guard matters: `fromJSON('[]')` as a matrix is an
error, so without it a repo with no root modules fails instead of doing nothing.

## `state-bucket/`

Each module creates the bucket, turns on the settings a state bucket actually needs, and outputs the
matching `backend` block. They are deliberately small — a bucket, its versioning, its encryption, and
a lifecycle rule.

**Versioning is the one setting you cannot skip.** Every apply overwrites the same object; a bad
state write is unrecoverable without an earlier version to roll back to.

The lifecycle rule (90 days by default) is the other half of that: with versioning on and no
expiry, every apply of every workspace leaves a version behind forever.

| | locking | note |
| --- | --- | --- |
| aws | `use_lockfile = true` | A lock object in the same bucket, Terraform ≥ 1.10. No DynamoDB table. |
| gcp | built in | The backend takes `prefix`, not an object name, and appends `<workspace>.tfstate` to it. |
| azure | built in | `shared_access_key_enabled = false` + `use_azuread_auth = true`, so whoever runs terraform needs **Storage Blob Data Contributor** on the container. The account's Owner role does not grant blob access. |

### The bootstrap chicken-and-egg

A module that creates the state bucket cannot keep its state in that bucket on the first apply. Each
`provider.tf` carries its own backend block commented out: apply once with local state, uncomment it,
then `terraform init -migrate-state` and commit. (That is the one case where `-migrate-state` is
right — after a `tfc-to-bucket` migration the state is already in the bucket, so you want
`-reconfigure`.)
