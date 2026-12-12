// Package migrate moves the current state of every selected Terraform Cloud
// workspace into an object-storage bucket, then repoints the local code at it.
package migrate

import (
	"context"
	"fmt"

	"gocloud.dev/blob"

	"github.com/Infra-Dots/tfc-to-bucket/internal/dest"
	"github.com/Infra-Dots/tfc-to-bucket/internal/rewrite"
	"github.com/Infra-Dots/tfc-to-bucket/internal/tfc"
)

type Status string

const (
	// StatusPlanned is what a --dry-run reports: resolved, nothing written.
	StatusPlanned  Status = "planned"
	StatusMigrated Status = "migrated"
	// StatusExists means the object was already there and --overwrite was not
	// given. The state is at the key, so the code may still be repointed.
	StatusExists  Status = "exists"
	StatusNoState Status = "no-state"
	StatusFailed  Status = "failed"
)

// Entry is one workspace's outcome.
type Entry struct {
	Workspace        string `json:"workspace"`
	Key              string `json:"key,omitempty"`
	URI              string `json:"uri,omitempty"`
	Status           Status `json:"status"`
	Reason           string `json:"reason,omitempty"`
	Serial           int64  `json:"serial,omitempty"`
	Lineage          string `json:"lineage,omitempty"`
	TerraformVersion string `json:"terraform_version,omitempty"`
	Bytes            int64  `json:"bytes,omitempty"`
	SHA256           string `json:"sha256,omitempty"`
	Backend          string `json:"backend,omitempty"`
}

type Report struct {
	Organization string           `json:"organization"`
	Destination  string           `json:"destination"`
	DryRun       bool             `json:"dry_run"`
	Workspaces   []Entry          `json:"workspaces"`
	Files        []rewrite.Result `json:"files,omitempty"`
}

// Failed reports whether anything went wrong, which decides the exit code.
func (r *Report) Failed() int {
	n := 0
	for _, e := range r.Workspaces {
		if e.Status == StatusFailed {
			n++
		}
	}
	for _, f := range r.Files {
		if f.Status == rewrite.StatusFailed {
			n++
		}
	}
	return n
}

type Options struct {
	TFC         tfc.Config
	DestURI     string
	KeyTemplate string
	Overwrite   bool
	DryRun      bool

	RewriteDir string
	Force      bool

	// OpenBucket overrides blob.OpenBucket. Tests set it to a memblob.
	OpenBucket func(ctx context.Context, urlstr string) (*blob.Bucket, error)

	Logf   func(format string, args ...any)
	Debugf func(format string, args ...any)
}

func (o Options) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

func Run(ctx context.Context, o Options) (*Report, error) {
	d, err := dest.Parse(o.DestURI)
	if err != nil {
		return nil, err
	}
	d.OpenBucket = o.OpenBucket

	// Fail on a key template the backend could never read before listing
	// anything: otherwise the same error arrives once per workspace, after a
	// round trip to the API.
	if _, err := d.Key(o.KeyTemplate, o.TFC.Organization, "probe"); err != nil {
		return nil, err
	}

	client, err := tfc.New(o.TFC)
	if err != nil {
		return nil, err
	}

	workspaces, err := client.Workspaces(ctx)
	if err != nil {
		return nil, err
	}

	if err := d.Open(ctx); err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()

	rep := &Report{
		Organization: o.TFC.Organization,
		Destination:  o.DestURI,
		DryRun:       o.DryRun,
	}
	// Workspaces whose state is at its key — the only ones whose code may be
	// repointed.
	targets := map[string]dest.Backend{}

	for i, w := range workspaces {
		e := Entry{
			Workspace:        w.Name,
			Serial:           w.Serial,
			Lineage:          w.Lineage,
			TerraformVersion: w.TerraformVersion,
		}
		o.logf("tfc: [%d/%d] %s", i+1, len(workspaces), w.Name)

		if w.DownloadURL == "" {
			e.Status, e.Reason = StatusNoState, "workspace has no current state version"
			rep.Workspaces = append(rep.Workspaces, e)
			continue
		}

		key, err := d.Key(o.KeyTemplate, o.TFC.Organization, w.Name)
		if err != nil {
			e.Status, e.Reason = StatusFailed, err.Error()
			rep.Workspaces = append(rep.Workspaces, e)
			continue
		}
		backend := d.Backend(key)
		e.Key, e.URI, e.Backend = key, d.URI(key), backend.RenderTerraform()

		exists, err := d.Exists(ctx, key)
		if err != nil {
			e.Status, e.Reason = StatusFailed, err.Error()
			rep.Workspaces = append(rep.Workspaces, e)
			continue
		}
		if exists && !o.Overwrite {
			e.Status, e.Reason = StatusExists, "object already exists; pass --overwrite to replace it"
			targets[w.Name] = backend
			rep.Workspaces = append(rep.Workspaces, e)
			continue
		}
		if o.DryRun {
			e.Status = StatusPlanned
			targets[w.Name] = backend
			rep.Workspaces = append(rep.Workspaces, e)
			continue
		}

		if err := o.copy(ctx, client, d, w, key, &e); err != nil {
			e.Status, e.Reason = StatusFailed, err.Error()
			rep.Workspaces = append(rep.Workspaces, e)
			continue
		}
		e.Status = StatusMigrated
		targets[w.Name] = backend
		rep.Workspaces = append(rep.Workspaces, e)
	}

	if o.RewriteDir != "" {
		files, err := rewrite.Run(rewrite.Options{
			Dir:          o.RewriteDir,
			Organization: o.TFC.Organization,
			Targets:      targets,
			DryRun:       o.DryRun,
			Force:        o.Force,
			Logf:         o.Logf,
		})
		rep.Files = files
		if err != nil {
			return rep, err
		}
	}
	return rep, nil
}

// copy streams one workspace's state to the bucket and verifies it landed.
func (o Options) copy(ctx context.Context, client *tfc.Client, d *dest.Dest, w tfc.Workspace, key string, e *Entry) error {
	body, err := client.Download(ctx, w)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()

	n, sum, err := d.Put(ctx, key, body)
	if err != nil {
		return err
	}
	e.Bytes, e.SHA256 = n, sum
	if n == 0 {
		return fmt.Errorf("downloaded state for %s was empty", w.Name)
	}
	return d.Verify(ctx, key, n, sum)
}
