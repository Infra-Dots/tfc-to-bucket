package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/Infra-Dots/tfc-to-bucket/internal/dest"
	"github.com/Infra-Dots/tfc-to-bucket/internal/migrate"
	"github.com/Infra-Dots/tfc-to-bucket/internal/rewrite"
	"github.com/Infra-Dots/tfc-to-bucket/internal/tfc"
)

func newMigrateCommand() *cobra.Command {
	var (
		o       migrate.Options
		token   string
		jsonOut bool
		debug   bool
	)

	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Copy every selected workspace's current state to a bucket",
		Example: "  tfc-to-bucket migrate --tfc-org acme --dest s3://acme-tf-states/tfc/?region=eu-west-1 --dry-run\n" +
			"  tfc-to-bucket migrate --tfc-org acme --dest gs://acme-tf-states/tfc/ --rewrite ./infra",
		SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			ctx := c.Context()
			if ctx == nil {
				ctx = context.Background()
			}

			// Progress on stderr so --json output on stdout stays clean.
			o.Logf = func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
			if debug {
				o.Debugf = o.Logf
			}
			o.TFC.Logf, o.TFC.Debugf = o.Logf, o.Debugf

			o.TFC.Token = tfc.ResolveToken(token, o.TFC.Host)
			if o.TFC.Token == "" {
				return fmt.Errorf("no TFC/TFE token: pass --tfc-token, set TFC_TOKEN or TFE_TOKEN, or run `terraform login`")
			}

			rep, err := migrate.Run(ctx, o)
			if rep == nil {
				return err
			}
			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				if encErr := enc.Encode(rep); encErr != nil {
					return encErr
				}
			} else {
				printReport(rep)
			}
			if err != nil {
				return err
			}
			if n := rep.Failed(); n > 0 {
				return fmt.Errorf("finished with %d failure(s)", n)
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&o.TFC.Organization, "tfc-org", "", "Terraform Cloud / Enterprise organization (required)")
	f.StringVar(&o.TFC.Host, "tfc-host", "", "TFC/TFE host (default app.terraform.io)")
	f.StringVar(&token, "tfc-token", "", "API token (falls back to TFC_TOKEN, TFE_TOKEN, then ~/.terraform.d/credentials.tfrc.json)")
	f.StringSliceVar(&o.TFC.Workspaces, "workspace", nil, "exact workspace name to include (repeatable; default all)")
	f.StringSliceVar(&o.TFC.Prefixes, "workspace-prefix", nil, "workspace name prefix to include (repeatable; union with --workspace)")
	f.StringVar(&o.DestURI, "dest", "", "destination: s3://bucket/prefix?region=…, gs://bucket/prefix, azblob://container/prefix?storage_account=… (required)")
	f.StringVar(&o.KeyTemplate, "key-template", "", "object key under the prefix (default per backend: "+defaultTemplates()+")")
	f.BoolVar(&o.Overwrite, "overwrite", false, "replace objects that already exist")
	f.StringVar(&o.RewriteDir, "rewrite", "", "directory to walk recursively, repointing each cloud {} block at the new backend")
	f.BoolVar(&o.Force, "force", false, "allow --rewrite outside a git repository (there is then no way to undo it)")
	f.BoolVar(&o.DryRun, "dry-run", false, "resolve everything and print the diffs, write nothing")
	f.BoolVar(&jsonOut, "json", false, "emit the report as JSON")
	f.BoolVar(&debug, "debug", false, "log every outgoing request URL to stderr")
	_ = cmd.MarkFlagRequired("tfc-org")
	_ = cmd.MarkFlagRequired("dest")

	return cmd
}

func defaultTemplates() string {
	var parts []string
	for _, s := range dest.Schemes() {
		d := &dest.Dest{Scheme: s}
		parts = append(parts, s+"="+d.DefaultTemplate())
	}
	return strings.Join(parts, ", ")
}

func printReport(r *migrate.Report) {
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "WORKSPACE\tSTATUS\tSERIAL\tBYTES\tLOCATION")
	for _, e := range r.Workspaces {
		loc := e.URI
		if e.Reason != "" && (e.Status == migrate.StatusFailed || e.Status == migrate.StatusNoState) {
			loc = e.Reason
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%s\n", e.Workspace, e.Status, e.Serial, e.Bytes, loc)
	}
	_ = w.Flush()

	if len(r.Files) > 0 {
		fmt.Println()
		fw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(fw, "FILE\tSTATUS\tWORKSPACE\tDETAIL")
		for _, f := range r.Files {
			_, _ = fmt.Fprintf(fw, "%s\t%s\t%s\t%s\n", f.Path, f.Status, f.Workspace, f.Reason)
		}
		_ = fw.Flush()

		for _, f := range r.Files {
			if f.Diff != "" {
				fmt.Printf("\n%s", f.Diff)
			}
		}
	}

	// Print the blocks nobody placed for the user: either --rewrite was not
	// used, or no file in the tree claimed that workspace.
	placed := map[string]bool{}
	for _, f := range r.Files {
		if f.Status == rewrite.StatusRewritten || f.Status == rewrite.StatusUnchanged {
			placed[f.Workspace] = true
		}
	}
	var pending []migrate.Entry
	for _, e := range r.Workspaces {
		if e.Backend != "" && !placed[e.Workspace] {
			pending = append(pending, e)
		}
	}
	if len(pending) > 0 {
		fmt.Println("\nBackend blocks to add by hand:")
		for _, e := range pending {
			fmt.Printf("\n# %s\n%s\n", e.Workspace, e.Backend)
		}
	}

	if r.DryRun {
		fmt.Println("\n(dry run — nothing was written)")
	} else {
		fmt.Println("\nNext: terraform init -reconfigure  (the state is already in the bucket, so -migrate-state is not needed)")
	}
}
