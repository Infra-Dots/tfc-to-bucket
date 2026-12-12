package dest

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		uri                    string
		wantScheme, wantHost   string
		wantPrefix, wantRegion string
		wantErr                string
	}{
		{uri: "s3://acme-tf/tfc/?region=eu-west-1", wantScheme: "s3", wantHost: "acme-tf", wantPrefix: "tfc", wantRegion: "eu-west-1"},
		{uri: "s3://acme-tf", wantScheme: "s3", wantHost: "acme-tf"},
		{uri: "gs://acme-tf/a/b/", wantScheme: "gs", wantHost: "acme-tf", wantPrefix: "a/b"},
		{uri: "azblob://states/tfc?storage_account=acme", wantScheme: "azblob", wantHost: "states", wantPrefix: "tfc"},
		{uri: "file:///tmp/x", wantErr: "unsupported scheme"},
		{uri: "s3://", wantErr: "missing bucket"},
		{uri: "acme-tf/tfc", wantErr: "unsupported scheme"},
	}
	for _, tc := range cases {
		t.Run(tc.uri, func(t *testing.T) {
			d, err := Parse(tc.uri)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if d.Scheme != tc.wantScheme || d.Host != tc.wantHost || d.Prefix != tc.wantPrefix {
				t.Errorf("got scheme=%q host=%q prefix=%q", d.Scheme, d.Host, d.Prefix)
			}
			if got := d.Query.Get("region"); got != tc.wantRegion {
				t.Errorf("region = %q, want %q", got, tc.wantRegion)
			}
		})
	}
}

// The destination URI's path is a key prefix, never part of the bucket URL:
// gocloud.dev reads the host as the bucket name and ignores the path.
func TestBucketURLDropsPrefix(t *testing.T) {
	d, err := Parse("s3://acme-tf/tfc/nested/?region=eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := d.bucketURL(); got != "s3://acme-tf?region=eu-west-1" {
		t.Errorf("bucketURL = %q", got)
	}
}

func TestKey(t *testing.T) {
	cases := []struct {
		name, uri, tmpl, workspace, want, wantErr string
	}{
		{name: "s3 default", uri: "s3://b/tfc/", workspace: "prod-network", want: "tfc/prod-network/terraform.tfstate"},
		{name: "s3 no prefix", uri: "s3://b", workspace: "prod", want: "prod/terraform.tfstate"},
		{name: "azure default", uri: "azblob://c/tfc", workspace: "prod", want: "tfc/prod/terraform.tfstate"},
		{name: "gcs default", uri: "gs://b/tfc", workspace: "prod", want: "tfc/prod/default.tfstate"},
		{name: "custom template", uri: "s3://b", tmpl: "{{.Organization}}/{{.Workspace}}.tfstate", workspace: "prod", want: "acme/prod.tfstate"},
		// The gcs backend appends <workspace>.tfstate to its prefix, so any
		// other object name is unreadable by it.
		{name: "gcs rejects a non-default name", uri: "gs://b", tmpl: "{{.Workspace}}/terraform.tfstate", workspace: "prod",
			wantErr: "cannot be read by the gcs backend"},
		{name: "directory key rejected", uri: "s3://b", tmpl: "{{.Workspace}}/", workspace: "prod", wantErr: "ends in /"},
		{name: "traversal rejected", uri: "s3://b", tmpl: "../{{.Workspace}}", workspace: "prod", wantErr: "no parent references"},
		{name: "bad template", uri: "s3://b", tmpl: "{{.Nope", workspace: "prod", wantErr: "key template"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := Parse(tc.uri)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.Key(tc.tmpl, "acme", tc.workspace)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("key = %q, want %q", got, tc.want)
			}
		})
	}
}
