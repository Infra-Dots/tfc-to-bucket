package tfc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveTokenPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.tfrc.json")
	if err := os.WriteFile(path, []byte(`{"credentials":{"app.terraform.io":{"token":"from-file"},"tfe.acme.io":{"token":"tfe-file"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CLI_CONFIG_DIR", dir)

	if got := ResolveToken("explicit", ""); got != "explicit" {
		t.Errorf("explicit token = %q", got)
	}
	t.Setenv("TFE_TOKEN", "from-tfe-env")
	if got := ResolveToken("", ""); got != "from-tfe-env" {
		t.Errorf("TFE_TOKEN = %q", got)
	}
	t.Setenv("TFC_TOKEN", "from-tfc-env")
	if got := ResolveToken("", ""); got != "from-tfc-env" {
		t.Errorf("TFC_TOKEN should win over TFE_TOKEN, got %q", got)
	}
	t.Setenv("TFC_TOKEN", "")
	t.Setenv("TFE_TOKEN", "")
	if got := ResolveToken("", ""); got != "from-file" {
		t.Errorf("credentials file (default host) = %q", got)
	}
	if got := ResolveToken("", "tfe.acme.io"); got != "tfe-file" {
		t.Errorf("credentials file (TFE host) = %q", got)
	}
	if got := ResolveToken("", "unknown.host"); got != "" {
		t.Errorf("unknown host = %q, want empty", got)
	}
}
