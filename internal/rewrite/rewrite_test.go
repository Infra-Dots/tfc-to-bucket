package rewrite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Infra-Dots/tfc-to-bucket/internal/dest"
)

// targets builds the backend the migration would have produced for
// prod-network in an S3 bucket.
func targets(t *testing.T) map[string]dest.Backend {
	t.Helper()
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	d, err := dest.Parse("s3://acme-tf/tfc/?region=eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]dest.Backend{
		"prod-network": d.Backend("tfc/prod-network/terraform.tfstate"),
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runOne(t *testing.T, body string) (Result, string, string) {
	t.Helper()
	dir := writeTree(t, map[string]string{"main.tf": body})
	res, err := Run(Options{Dir: dir, Organization: "acme", Targets: targets(t)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("got %d results, want 1", len(res))
	}
	after, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	return res[0], string(after), dir
}

const cloudBlockFile = `terraform {
  # pinned with the platform team
  required_version = ">= 1.10"

  cloud {
    organization = "acme"

    workspaces {
      name = "prod-network"
    }
  }

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

provider "aws" {
  region = "eu-west-1"
}
`

func TestRewriteCloudBlockTouchesNothingElse(t *testing.T) {
	res, after, _ := runOne(t, cloudBlockFile)
	if res.Status != StatusRewritten || res.Workspace != "prod-network" {
		t.Fatalf("status = %s %s (%s)", res.Status, res.Workspace, res.Reason)
	}
	want := `terraform {
  # pinned with the platform team
  required_version = ">= 1.10"

  backend "s3" {
    bucket       = "acme-tf"
    key          = "tfc/prod-network/terraform.tfstate"
    region       = "eu-west-1"
    use_lockfile = true
  }

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

provider "aws" {
  region = "eu-west-1"
}
`
	if after != want {
		t.Errorf("got:\n%s\nwant:\n%s", after, want)
	}
	if !strings.Contains(res.Diff, `-  cloud {`) || !strings.Contains(res.Diff, `+  backend "s3" {`) {
		t.Errorf("diff does not show the replacement:\n%s", res.Diff)
	}
}

func TestRewriteIsIdempotent(t *testing.T) {
	dir := writeTree(t, map[string]string{"main.tf": cloudBlockFile})
	tg := targets(t)
	if _, err := Run(Options{Dir: dir, Organization: "acme", Targets: tg}); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(Options{Dir: dir, Organization: "acme", Targets: tg})
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Status != StatusUnchanged || res[0].Workspace != "prod-network" {
		t.Errorf("second run = %s %s (%s), want unchanged", res[0].Status, res[0].Workspace, res[0].Reason)
	}
	second, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Error("second run changed the file")
	}
}

func TestRewriteStatuses(t *testing.T) {
	cases := []struct {
		name, body string
		want       Status
		reason     string
	}{
		{
			name: "backend remote with a name",
			body: "terraform {\n  backend \"remote\" {\n    organization = \"acme\"\n\n    workspaces {\n      name = \"prod-network\"\n    }\n  }\n}\n",
			want: StatusRewritten,
		},
		{
			name:   "prefix selects many workspaces",
			body:   "terraform {\n  cloud {\n    organization = \"acme\"\n    workspaces {\n      prefix = \"prod-\"\n    }\n  }\n}\n",
			want:   StatusAmbiguous,
			reason: "selects many workspaces",
		},
		{
			name:   "tags select many workspaces",
			body:   "terraform {\n  cloud {\n    organization = \"acme\"\n    workspaces {\n      tags = [\"prod\"]\n    }\n  }\n}\n",
			want:   StatusAmbiguous,
			reason: "selects many workspaces",
		},
		{
			name:   "another organization",
			body:   "terraform {\n  cloud {\n    organization = \"other-co\"\n    workspaces {\n      name = \"prod-network\"\n    }\n  }\n}\n",
			want:   StatusSkipped,
			reason: `organization "other-co"`,
		},
		{
			name:   "workspace was not migrated",
			body:   "terraform {\n  cloud {\n    organization = \"acme\"\n    workspaces {\n      name = \"never-migrated\"\n    }\n  }\n}\n",
			want:   StatusSkipped,
			reason: "no migrated state",
		},
		{
			name:   "no workspaces block",
			body:   "terraform {\n  cloud {\n    organization = \"acme\"\n  }\n}\n",
			want:   StatusSkipped,
			reason: "no workspaces {}",
		},
		{
			name:   "interpolated workspace name",
			body:   "terraform {\n  cloud {\n    organization = \"acme\"\n    workspaces {\n      name = var.ws\n    }\n  }\n}\n",
			want:   StatusAmbiguous,
			reason: "not a literal string",
		},
		{
			name:   "someone else's s3 backend is never touched",
			body:   "terraform {\n  backend \"s3\" {\n    bucket = \"other-bucket\"\n    key    = \"x/terraform.tfstate\"\n  }\n}\n",
			want:   StatusSkipped,
			reason: "no cloud {}",
		},
		{
			name:   "not terraform at all",
			body:   "variable \"x\" {\n  type = string\n}\n",
			want:   StatusSkipped,
			reason: "no cloud {}",
		},
		{
			name:   "unparseable file",
			body:   "terraform {\n  cloud {\n",
			want:   StatusSkipped,
			reason: "does not parse",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, after, _ := runOne(t, tc.body)
			if res.Status != tc.want {
				t.Fatalf("status = %s (%s), want %s", res.Status, res.Reason, tc.want)
			}
			if tc.reason != "" && !strings.Contains(res.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to mention %q", res.Reason, tc.reason)
			}
			if tc.want != StatusRewritten && after != tc.body {
				t.Errorf("file was modified despite status %s:\n%s", res.Status, after)
			}
		})
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	dir := writeTree(t, map[string]string{"main.tf": cloudBlockFile})
	res, err := Run(Options{Dir: dir, Organization: "acme", Targets: targets(t), DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Status != StatusRewritten {
		t.Fatalf("status = %s", res[0].Status)
	}
	if res[0].Diff == "" {
		t.Error("dry run produced no diff")
	}
	after, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != cloudBlockFile {
		t.Error("dry run modified the file")
	}
}

func TestWalkSkipsNoiseAndNonTerraformFiles(t *testing.T) {
	dir := writeTree(t, map[string]string{
		"live/main.tf":              cloudBlockFile,
		".terraform/modules/mod.tf": cloudBlockFile,
		"vendor/dep/main.tf":        cloudBlockFile,
		"terraform.tfvars":          "x = 1\n",
		"main.tf.json":              "{}",
	})
	res, err := Run(Options{Dir: dir, Organization: "acme", Targets: targets(t)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || !strings.HasSuffix(res[0].Path, filepath.Join("live", "main.tf")) {
		for _, r := range res {
			t.Logf("considered %s", r.Path)
		}
		t.Fatalf("got %d files, want only live/main.tf", len(res))
	}
}

// Without a git repo there is no undo, so a real write is refused up front —
// before any file is touched.
func TestRefusesToWriteOutsideGit(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(cloudBlockFile), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Run(Options{Dir: dir, Organization: "acme", Targets: targets(t)})
	if err == nil || !strings.Contains(err.Error(), "not inside a git repository") {
		t.Fatalf("err = %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if string(after) != cloudBlockFile {
		t.Error("file was modified despite the refusal")
	}

	if _, err := Run(Options{Dir: dir, Organization: "acme", Targets: targets(t), Force: true}); err != nil {
		t.Fatalf("--force still refused: %v", err)
	}
	forced, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if string(forced) == cloudBlockFile {
		t.Error("--force did not rewrite the file")
	}

	// A dry run never needs the escape hatch.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "main.tf"), []byte(cloudBlockFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(Options{Dir: dir2, Organization: "acme", Targets: targets(t), DryRun: true}); err != nil {
		t.Fatalf("dry run refused outside git: %v", err)
	}
}

func TestRewritePreservesFileMode(t *testing.T) {
	dir := writeTree(t, map[string]string{"main.tf": cloudBlockFile})
	path := filepath.Join(dir, "main.tf")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(Options{Dir: dir, Organization: "acme", Targets: targets(t)}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}
