package dest

import (
	"os"
	"strings"

	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
)

// Attr is one backend attribute. cty keeps strings and bools apart so the
// rendered HCL quotes the former and not the latter.
type Attr struct {
	Name  string
	Value cty.Value
}

// Backend is the `backend "<type>" {}` block that reads a given key. It is
// both printed in the report and written into the user's code by the rewriter,
// so there is exactly one renderer.
type Backend struct {
	Type  string
	Attrs []Attr
}

// Backend builds the block for key. Attributes the destination URI does not
// supply (region, storage account) are omitted rather than guessed wrong —
// both backends also read them from the environment.
func (d *Dest) Backend(key string) Backend {
	b := Backend{Type: d.BackendType()}
	add := func(name string, v cty.Value) { b.Attrs = append(b.Attrs, Attr{name, v}) }

	switch d.Scheme {
	case "s3":
		add("bucket", cty.StringVal(d.Host))
		add("key", cty.StringVal(key))
		if r := firstNonEmpty(d.Query.Get("region"), os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION")); r != "" {
			add("region", cty.StringVal(r))
		}
		// Native S3 locking (Terraform >= 1.10) — no DynamoDB table needed.
		add("use_lockfile", cty.True)
	case "gs":
		add("bucket", cty.StringVal(d.Host))
		add("prefix", cty.StringVal(strings.TrimSuffix(strings.TrimSuffix(key, "default.tfstate"), "/")))
	case "azblob":
		if a := firstNonEmpty(d.Query.Get("storage_account"), os.Getenv("AZURE_STORAGE_ACCOUNT")); a != "" {
			add("storage_account_name", cty.StringVal(a))
		}
		add("container_name", cty.StringVal(d.Host))
		add("key", cty.StringVal(key))
		add("use_azuread_auth", cty.True)
	}
	return b
}

// Ident is the subset of attributes that says *where* the state is. The
// rewriter compares these to decide a file already points at this bucket.
func (b Backend) Ident() map[string]string {
	out := map[string]string{}
	for _, a := range b.Attrs {
		switch a.Name {
		case "bucket", "container_name", "key", "prefix":
			out[a.Name] = a.Value.AsString()
		}
	}
	return out
}

// Render returns the block indented by indent, with no trailing newline.
func (b Backend) Render(indent string) string {
	f := hclwrite.NewEmptyFile()
	blk := f.Body().AppendNewBlock("backend", []string{b.Type})
	for _, a := range b.Attrs {
		blk.Body().SetAttributeValue(a.Name, a.Value)
	}
	src := strings.TrimRight(string(hclwrite.Format(f.Bytes())), "\n")
	if indent == "" {
		return src
	}
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = indent + l
		}
	}
	return strings.Join(lines, "\n")
}

// RenderTerraform wraps the block in a terraform {} block, for the report and
// for anyone who has to paste it by hand.
func (b Backend) RenderTerraform() string {
	return "terraform {\n" + b.Render("  ") + "\n}"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
