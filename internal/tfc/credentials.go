package tfc

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// ResolveToken finds an API token for host, in order: the explicit value, then
// TFC_TOKEN, then TFE_TOKEN, then the credentials file the terraform CLI
// itself writes (`terraform login`). Returns "" when nothing is configured.
func ResolveToken(explicit, host string) string {
	if explicit != "" {
		return explicit
	}
	for _, env := range []string{"TFC_TOKEN", "TFE_TOKEN"} {
		if v := os.Getenv(env); v != "" {
			return v
		}
	}
	if host == "" {
		host = DefaultHost
	}
	return tokenFromCredentialsFile(credentialsPath(), host)
}

func credentialsPath() string {
	// Terraform honours TF_CLI_CONFIG_FILE for the CLI config, but the
	// credentials file is always next to it in the same directory.
	if dir := os.Getenv("TF_CLI_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "credentials.tfrc.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".terraform.d", "credentials.tfrc.json")
}

func tokenFromCredentialsFile(path, host string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var f struct {
		Credentials map[string]struct {
			Token string `json:"token"`
		} `json:"credentials"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return ""
	}
	return f.Credentials[host].Token
}
