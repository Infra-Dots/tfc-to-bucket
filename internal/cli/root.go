package cli

import "github.com/spf13/cobra"

// version is injected by goreleaser via -ldflags; "dev" for local builds.
var version = "dev"

func New() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tfc-to-bucket",
		Short: "Migrate Terraform Cloud / Enterprise state to an S3, GCS or Azure Blob backend",
		Long: "Lists the workspaces of a Terraform Cloud / Enterprise organization, writes each\n" +
			"workspace's current state to a bucket at the key its Terraform backend reads, and\n" +
			"repoints the local code's cloud {} blocks at the new backend.",
		SilenceUsage: true,
		Version:      version,
	}
	cmd.AddCommand(newMigrateCommand())
	return cmd
}
