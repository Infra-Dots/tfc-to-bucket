package migrate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gocloud.dev/blob"
	"gocloud.dev/blob/fileblob"

	"github.com/Infra-Dots/tfc-to-bucket/internal/rewrite"
	"github.com/Infra-Dots/tfc-to-bucket/internal/tfc"
)

// A real state blob: the migration must preserve lineage and serial verbatim,
// which is the whole point of streaming the bytes through untouched.
const stateJSON = `{"version":4,"terraform_version":"1.9.8","serial":12,"lineage":"6f1b6a3e-1111-2222-3333-444455556666","outputs":{},"resources":[]}`

type fixture struct {
	srv     *httptest.Server
	bucket  string // local directory standing in for the bucket
	rewrite string // local directory with .tf files
	fail    map[string]bool
}

// rewriteTransport points the client's https://tfe.example.com URLs at the
// test server.
type rewriteTransport struct{ base *url.URL }

func (t rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	c.URL.Scheme, c.URL.Host = t.base.Scheme, t.base.Host
	return http.DefaultTransport.RoundTrip(c)
}

const cloudBlockFile = `terraform {
  required_version = ">= 1.10"

  cloud {
    organization = "acme"

    workspaces {
      name = "prod-network"
    }
  }
}
`

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{bucket: t.TempDir(), rewrite: t.TempDir(), fail: map[string]bool{}}

	if err := os.MkdirAll(filepath.Join(f.rewrite, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.rewrite, "main.tf"), []byte(cloudBlockFile), 0o644); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v2/organizations/acme/workspaces", func(w http.ResponseWriter, r *http.Request) {
		base := "https://" + r.Host
		_, _ = fmt.Fprintf(w, `{
		  "data": [
		    {"id":"ws-1","attributes":{"name":"prod-network"},"relationships":{"current-state-version":{"data":{"id":"sv-1"}}}},
		    {"id":"ws-2","attributes":{"name":"fresh"},"relationships":{"current-state-version":{"data":null}}}
		  ],
		  "included": [
		    {"id":"sv-1","type":"state-versions","attributes":{"hosted-state-download-url":"%s/archivist/sv-1","serial":12,"lineage":"6f1b6a3e-1111-2222-3333-444455556666","terraform-version":"1.9.8"}}
		  ],
		  "meta": {"pagination": {"next-page": null}}
		}`, base)
	})
	mux.HandleFunc("/archivist/", func(w http.ResponseWriter, r *http.Request) {
		if f.fail[r.URL.Path] {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, stateJSON)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) options(t *testing.T) Options {
	t.Helper()
	u, err := url.Parse(f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return Options{
		TFC: tfc.Config{
			Host:         "tfe.example.com",
			Token:        "tok",
			Organization: "acme",
			HTTPClient:   &http.Client{Transport: rewriteTransport{u}},
		},
		DestURI:    "s3://acme-tf/tfc/?region=eu-west-1",
		RewriteDir: f.rewrite,
		OpenBucket: func(context.Context, string) (*blob.Bucket, error) {
			return fileblob.OpenBucket(f.bucket, &fileblob.Options{CreateDir: true})
		},
	}
}

func (f *fixture) object(t *testing.T, key string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.bucket, filepath.FromSlash(key)))
	if err != nil {
		t.Fatalf("object %s: %v", key, err)
	}
	return string(b)
}

const prodKey = "tfc/prod-network/terraform.tfstate"

func entry(t *testing.T, r *Report, ws string) Entry {
	t.Helper()
	for _, e := range r.Workspaces {
		if e.Workspace == ws {
			return e
		}
	}
	t.Fatalf("no entry for %s in %+v", ws, r.Workspaces)
	return Entry{}
}

func TestMigrateEndToEnd(t *testing.T) {
	f := newFixture(t)
	rep, err := Run(context.Background(), f.options(t))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed() != 0 {
		t.Fatalf("failures: %+v", rep.Workspaces)
	}

	e := entry(t, rep, "prod-network")
	if e.Status != StatusMigrated {
		t.Errorf("status = %s (%s)", e.Status, e.Reason)
	}
	if e.Key != prodKey || e.URI != "s3://acme-tf/"+prodKey {
		t.Errorf("key = %q uri = %q", e.Key, e.URI)
	}
	if e.Serial != 12 || e.Lineage == "" {
		t.Errorf("state version metadata not reported: %+v", e)
	}
	if got := f.object(t, prodKey); got != stateJSON {
		t.Errorf("state was not stored verbatim:\ngot:  %s\nwant: %s", got, stateJSON)
	}
	if int(e.Bytes) != len(stateJSON) {
		t.Errorf("bytes = %d, want %d", e.Bytes, len(stateJSON))
	}

	// A workspace that was never applied is reported, not silently dropped.
	if got := entry(t, rep, "fresh").Status; got != StatusNoState {
		t.Errorf("fresh workspace status = %s, want %s", got, StatusNoState)
	}

	if len(rep.Files) != 1 || rep.Files[0].Status != rewrite.StatusRewritten {
		t.Fatalf("files = %+v", rep.Files)
	}
	after, err := os.ReadFile(filepath.Join(f.rewrite, "main.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), `key          = "`+prodKey+`"`) {
		t.Errorf("code was not repointed:\n%s", after)
	}
	if !strings.Contains(string(after), `required_version = ">= 1.10"`) {
		t.Errorf("rewrite lost the rest of the terraform block:\n%s", after)
	}
}

func TestMigrateDryRunWritesNothing(t *testing.T) {
	f := newFixture(t)
	o := f.options(t)
	o.DryRun = true
	rep, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got := entry(t, rep, "prod-network").Status; got != StatusPlanned {
		t.Errorf("status = %s, want %s", got, StatusPlanned)
	}
	if _, err := os.Stat(filepath.Join(f.bucket, filepath.FromSlash(prodKey))); !os.IsNotExist(err) {
		t.Error("dry run wrote to the bucket")
	}
	after, _ := os.ReadFile(filepath.Join(f.rewrite, "main.tf"))
	if string(after) != cloudBlockFile {
		t.Error("dry run edited the code")
	}
	// The diff is still produced, so the dry run is reviewable.
	if len(rep.Files) != 1 || rep.Files[0].Diff == "" {
		t.Errorf("dry run produced no diff: %+v", rep.Files)
	}
}

func TestMigrateSkipsExistingObjectThenOverwrites(t *testing.T) {
	f := newFixture(t)
	if _, err := Run(context.Background(), f.options(t)); err != nil {
		t.Fatal(err)
	}

	// Second run: the object is there, so it is left alone — but the code is
	// still considered, and reports unchanged.
	rep, err := Run(context.Background(), f.options(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := entry(t, rep, "prod-network").Status; got != StatusExists {
		t.Errorf("status = %s, want %s", got, StatusExists)
	}
	if len(rep.Files) != 1 || rep.Files[0].Status != rewrite.StatusUnchanged {
		t.Errorf("files = %+v, want unchanged", rep.Files)
	}

	// Tamper with the stored object, then prove --overwrite replaces it.
	if err := os.WriteFile(filepath.Join(f.bucket, filepath.FromSlash(prodKey)), []byte(`{"stale":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	o := f.options(t)
	o.Overwrite = true
	rep, err = Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got := entry(t, rep, "prod-network").Status; got != StatusMigrated {
		t.Errorf("overwrite status = %s", got)
	}
	if got := f.object(t, prodKey); got != stateJSON {
		t.Errorf("object after --overwrite = %s", got)
	}
}

// A download failure must not take the run down, must not repoint the code at
// a key with no state behind it, and must make the exit code non-zero.
func TestMigrateFailureIsIsolated(t *testing.T) {
	f := newFixture(t)
	f.fail["/archivist/sv-1"] = true
	rep, err := Run(context.Background(), f.options(t))
	if err != nil {
		t.Fatal(err)
	}
	e := entry(t, rep, "prod-network")
	if e.Status != StatusFailed || !strings.Contains(e.Reason, "500") {
		t.Errorf("entry = %+v", e)
	}
	if rep.Failed() != 1 {
		t.Errorf("Failed() = %d, want 1", rep.Failed())
	}
	if _, err := os.Stat(filepath.Join(f.bucket, filepath.FromSlash(prodKey))); !os.IsNotExist(err) {
		t.Error("a failed download still left an object behind")
	}
	if len(rep.Files) != 1 || rep.Files[0].Status != rewrite.StatusSkipped {
		t.Fatalf("files = %+v, want skipped", rep.Files)
	}
	if !strings.Contains(rep.Files[0].Reason, "no migrated state") {
		t.Errorf("reason = %q", rep.Files[0].Reason)
	}
	after, _ := os.ReadFile(filepath.Join(f.rewrite, "main.tf"))
	if string(after) != cloudBlockFile {
		t.Error("code was repointed at a key with no state")
	}
}

// A key template the destination's backend could never read is rejected up
// front, not once per workspace after a round trip to the API.
func TestMigrateRejectsUnreadableKeyTemplateBeforeListing(t *testing.T) {
	f := newFixture(t)
	o := f.options(t)
	o.DestURI = "gs://acme-tf/tfc/"
	o.KeyTemplate = "{{.Workspace}}/terraform.tfstate"
	rep, err := Run(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "gcs backend") {
		t.Fatalf("err = %v, want it to name the gcs backend", err)
	}
	if rep != nil {
		t.Errorf("a rejected template still produced a report: %+v", rep)
	}
	after, _ := os.ReadFile(filepath.Join(f.rewrite, "main.tf"))
	if string(after) != cloudBlockFile {
		t.Error("code was edited despite the refusal")
	}
}
