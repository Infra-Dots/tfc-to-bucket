# tfc-to-bucket

Migrate Terraform Cloud / Terraform Enterprise state into your own S3, GCS or Azure Blob bucket — and
repoint your code at it.

HCP Terraform has no state export. Leaving means, for every workspace: find its ID, fetch the current
state version, follow the download URL with a bearer token, upload the blob to the right key,
hand-edit the `cloud {}` block, then `terraform init`. `tfc-to-bucket` is that, once, for every
workspace in the organization, with a dry run first.

## Install

```bash
go install github.com/Infra-Dots/tfc-to-bucket/cmd/tfc-to-bucket@latest   # or:
go build -o tfc-to-bucket ./cmd/tfc-to-bucket
```

Requires Go 1.26 or newer. Pre-built binaries are attached to each [release](../../releases).

## Usage

Look before you leap — this resolves every workspace, key and file edit, and writes nothing:

```bash
export TFC_TOKEN=...          # or TFE_TOKEN, or just run `terraform login`
tfc-to-bucket migrate \
  --tfc-org acme \
  --dest s3://acme-tf-states/tfc/?region=eu-west-1 \
  --rewrite ./infra \
  --dry-run
```

Then run it for real, and read `git diff` before committing:

```bash
tfc-to-bucket migrate \
  --tfc-org acme \
  --dest s3://acme-tf-states/tfc/?region=eu-west-1 \
  --rewrite ./infra
```

Self-hosted TFE and a subset of workspaces:

```bash
tfc-to-bucket migrate \
  --tfc-host tfe.acme.internal \
  --tfc-org acme \
  --workspace-prefix prod- \
  --workspace shared-services \
  --dest gs://acme-tf-states/tfc/
```

`--json` emits the whole report (workspaces, keys, serials, sha256s, file outcomes) for CI.

### Destinations and credentials

| `--dest` | credentials |
| --- | --- |
| `s3://bucket/prefix?region=eu-west-1` | the usual AWS chain: `AWS_PROFILE`, env keys, instance role |
| `gs://bucket/prefix` | Application Default Credentials (`gcloud auth application-default login`) |
| `azblob://container/prefix?storage_account=acme` | `AZURE_STORAGE_KEY`, a connection string, SAS token, or `az login` |

The bucket must already exist. This tool creates no buckets, no IAM, and no DynamoDB lock table — the
generated S3 backend uses `use_lockfile = true` (native S3 locking, Terraform ≥ 1.10) instead.

### The key is not free

Each backend decides where it looks, so `--key-template` defaults per destination and is validated:

| `--dest` | object the backend reads | default template |
| --- | --- | --- |
| `s3://` | exactly `key` | `{{.Workspace}}/terraform.tfstate` |
| `gs://` | `<prefix>/<workspace>.tfstate` | `{{.Workspace}}/default.tfstate` |
| `azblob://` | exactly `key` | `{{.Workspace}}/terraform.tfstate` |

The GCS backend appends the Terraform workspace name to its prefix, so the object has to be called
`default.tfstate`. A template that would produce anything else is refused rather than written
somewhere the backend will never look.

State bytes are streamed verbatim — never decoded and re-encoded — so `serial` and `lineage` survive
exactly, and every object is read back and compared by sha256 before it counts as migrated.

## `--rewrite <dir>`

Walks the directory recursively for `*.tf` (skipping `.git/`, `.terraform/`, `vendor/`,
`node_modules/`) and replaces each `cloud {}` / `backend "remote" {}` block with the backend block
for the workspace that block names. Only the block changes: the replacement is byte-range surgery on
the parsed file, so comments, alignment, `required_version` and `required_providers` come out
untouched.

Which workspace a file belongs to is read from `workspaces { name = "…" }`, never guessed:

| the block says | outcome |
| --- | --- |
| `workspaces { name = "prod-network" }` | **rewritten** |
| `workspaces { prefix = … }` or `{ tags = [… ] }` | **ambiguous** — selects many workspaces, so no single `key` exists; left alone |
| `organization` is some other org | **skipped** |
| the named workspace did not migrate | **skipped** — code is never pointed at a key with no state behind it |
| already this bucket and key | **unchanged** — re-runs are no-ops |
| `backend "s3"`/`"gcs"`/`"azurerm"` pointing elsewhere | **skipped** — someone else's backend is never touched |

Uploads run first, rewrites second. A real write requires a `.git` directory at or above the target
(git is the undo); `--force` overrides that, and `--dry-run` never needs it.

Not handled: `.tf.json`, Terragrunt `.hcl`, and inserting a backend into code that has no
`cloud {}` block — a TFC-managed workspace always has one.

## Examples

[`examples/`](examples/) has a GitHub Actions workflow that discovers every root module in a repo
(any directory with `provider.tf` or `backend.tf`) and plans each one as a matrix job, plus small
Terraform modules that create the state bucket itself for AWS, GCP and Azure — versioning on,
public access off, old versions expired.

## After the migration

1. `terraform init -reconfigure` in each repo. The state is already in the bucket, so
   `-migrate-state` is **not** what you want.
2. `terraform plan` — it must report **no changes**, and the serial must match the one in the report.
   That is the proof the migration worked.
3. Set the TFC workspace's execution mode to local, or delete the workspace.
4. Rotate the TFC token you just used.

## Not in v1

- **Workspace variables.** A bucket stores state, not variables, and the TFC API never returns
  sensitive values at all. Move them to `terraform.tfvars` or your secret store yourself.
- **State history.** Only the current state version is migrated; older versions stay in TFC.
- **Writes back to TFC.** The tool never deletes a workspace, changes execution mode or revokes a
  token.
- Terraform workspaces other than `default` inside one TFC workspace.

## What a bucket does not give you

A bucket is storage. It holds state and nothing else, which is the point — but some of what you
leave behind is load-bearing, and it is better to know now than in month three:

- **Who applied what, and from where.** TFC's run history is an audit log. S3 versioning tells you
  an object changed at 14:02; it cannot tell you who applied, from which commit, against which plan.
- **A gate between plan and apply.** Plan output in a PR comment is not the same thing as a human
  approving the plan that is about to be applied to the state.
- **Variables, especially the sensitive ones.** As above: the API will not give them up, so this is
  manual, per workspace, once.
- **Drift detection.** Nothing in a bucket notices that someone widened a security group by hand.

For a lot of teams the bucket plus the workflow in [`examples/`](examples/) is genuinely enough, and
this tool exists so that choice is cheap to make and cheap to reverse. If you get six months in and
find you have rebuilt half a platform in YAML, that platform is what we do:
[InfraDots](https://infradots.com) is a self-hostable one. The TFC read path in `internal/tfc` is
ported from [drifthound](https://github.com/Infra-Dots/drifthound), our open-source drift scanner,
and the backend rewriting here is the Go counterpart of what InfraDots runs when it imports a TFC
workspace. Same code, extracted, MPL-2.0.

## License

MPL-2.0
