// Package dest writes state blobs to an object-storage destination and knows
// which Terraform backend reads them back.
package dest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
	"text/template"

	"gocloud.dev/blob"

	// Registers the s3://, gs:// and azblob:// schemes with blob.OpenBucket.
	_ "gocloud.dev/blob/azureblob"
	_ "gocloud.dev/blob/gcsblob"
	_ "gocloud.dev/blob/s3blob"
)

// spec describes where a scheme's Terraform backend looks for state. Getting
// this wrong is a silent, total migration failure: the backend reads a key
// that is not there and plans to create the whole estate.
type spec struct {
	backend     string
	template    string
	validateKey func(key string) error
}

var specs = map[string]spec{
	// The s3 backend reads exactly `key`.
	"s3": {backend: "s3", template: "{{.Workspace}}/terraform.tfstate", validateKey: noTrailingSlash},
	// The gcs backend reads <prefix>/<workspace>.tfstate and appends the
	// workspace name itself, so the object must be named default.tfstate.
	"gs": {backend: "gcs", template: "{{.Workspace}}/default.tfstate", validateKey: mustBeDefaultTfstate},
	// The azurerm backend reads exactly `key`.
	"azblob": {backend: "azurerm", template: "{{.Workspace}}/terraform.tfstate", validateKey: noTrailingSlash},
}

// Schemes returns the supported destination schemes, for error messages.
func Schemes() []string { return []string{"s3", "gs", "azblob"} }

// Dest is a parsed destination URI plus, after Open, an open bucket.
type Dest struct {
	Scheme string
	Host   string // bucket (s3, gs) or container (azblob)
	Prefix string
	Query  url.Values

	// OpenBucket overrides blob.OpenBucket. Tests set it to a memblob.
	OpenBucket func(ctx context.Context, urlstr string) (*blob.Bucket, error)

	bucket *blob.Bucket
}

// Parse splits scheme://host/prefix?query. It touches no network.
func Parse(uri string) (*Dest, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return nil, fmt.Errorf("dest %q: %w", uri, err)
	}
	if _, ok := specs[u.Scheme]; !ok {
		return nil, fmt.Errorf("dest %q: unsupported scheme %q (want one of %s)", uri, u.Scheme, strings.Join(Schemes(), ", "))
	}
	if u.Host == "" {
		return nil, fmt.Errorf("dest %q: missing bucket/container name", uri)
	}
	return &Dest{
		Scheme: u.Scheme,
		Host:   u.Host,
		Prefix: strings.Trim(u.Path, "/"),
		Query:  u.Query(),
	}, nil
}

// DefaultTemplate is the key template for this destination's backend.
func (d *Dest) DefaultTemplate() string { return specs[d.Scheme].template }

// BackendType is the Terraform backend that reads this destination.
func (d *Dest) BackendType() string { return specs[d.Scheme].backend }

// bucketURL is what gocloud.dev wants: the host is the bucket and the path is
// ignored, so the prefix is ours to apply to every key.
func (d *Dest) bucketURL() string {
	u := d.Scheme + "://" + d.Host
	if q := d.Query.Encode(); q != "" {
		u += "?" + q
	}
	return u
}

func (d *Dest) Open(ctx context.Context) error {
	open := d.OpenBucket
	if open == nil {
		open = blob.OpenBucket
	}
	b, err := open(ctx, d.bucketURL())
	if err != nil {
		return fmt.Errorf("open %s: %w", d.bucketURL(), err)
	}
	d.bucket = b
	return nil
}

func (d *Dest) Close() error {
	if d.bucket == nil {
		return nil
	}
	return d.bucket.Close()
}

// Key renders tmpl for a workspace, applies the destination prefix, and
// validates the result against the backend's own layout.
func (d *Dest) Key(tmpl, organization, workspace string) (string, error) {
	if tmpl == "" {
		tmpl = d.DefaultTemplate()
	}
	t, err := template.New("key").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "", fmt.Errorf("key template: %w", err)
	}
	var sb strings.Builder
	if err := t.Execute(&sb, struct{ Workspace, Organization string }{workspace, organization}); err != nil {
		return "", fmt.Errorf("key template: %w", err)
	}
	key := path.Join(d.Prefix, sb.String())
	if strings.HasSuffix(sb.String(), "/") {
		// path.Join eats it, but the user asked for a directory.
		key += "/"
	}
	if err := validateKey(d.Scheme, key); err != nil {
		return "", err
	}
	return key, nil
}

func validateKey(scheme, key string) error {
	if key == "" || key == "." {
		return fmt.Errorf("key template produced an empty key")
	}
	if strings.HasPrefix(key, "/") || strings.Contains(key, "..") {
		return fmt.Errorf("key %q must be a relative path with no parent references", key)
	}
	return specs[scheme].validateKey(key)
}

func noTrailingSlash(key string) error {
	if strings.HasSuffix(key, "/") {
		return fmt.Errorf("key %q ends in / — it must name an object, not a directory", key)
	}
	return nil
}

func mustBeDefaultTfstate(key string) error {
	if key != "default.tfstate" && !strings.HasSuffix(key, "/default.tfstate") {
		return fmt.Errorf("key %q cannot be read by the gcs backend: it appends <workspace>.tfstate to its prefix, "+
			"so the object must be named default.tfstate (e.g. %s)", key, path.Join(path.Dir(key), "default.tfstate"))
	}
	return nil
}

// URI is the full location of key, for reports.
func (d *Dest) URI(key string) string { return d.Scheme + "://" + d.Host + "/" + key }

func (d *Dest) Exists(ctx context.Context, key string) (bool, error) {
	return d.bucket.Exists(ctx, key)
}

// Put streams r to key verbatim and returns the byte count and sha256. The
// bytes are never decoded: serial and lineage have to survive unchanged.
func (d *Dest) Put(ctx context.Context, key string, r io.Reader) (int64, string, error) {
	w, err := d.bucket.NewWriter(ctx, key, &blob.WriterOptions{ContentType: "application/json"})
	if err != nil {
		return 0, "", fmt.Errorf("write %s: %w", d.URI(key), err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(w, h), r)
	closeErr := w.Close()
	if copyErr != nil {
		return n, "", fmt.Errorf("write %s: %w", d.URI(key), copyErr)
	}
	if closeErr != nil {
		return n, "", fmt.Errorf("write %s: %w", d.URI(key), closeErr)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// Verify re-reads key and checks it against what Put reported. It is the only
// proof the state actually landed.
func (d *Dest) Verify(ctx context.Context, key string, wantBytes int64, wantSHA string) error {
	r, err := d.bucket.NewReader(ctx, key, nil)
	if err != nil {
		return fmt.Errorf("verify %s: %w", d.URI(key), err)
	}
	defer func() { _ = r.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return fmt.Errorf("verify %s: %w", d.URI(key), err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); n != wantBytes || got != wantSHA {
		return fmt.Errorf("verify %s: wrote %d bytes sha256=%s, read back %d bytes sha256=%s", d.URI(key), wantBytes, wantSHA, n, got)
	}
	return nil
}
