// Package rewrite repoints Terraform code at a new backend: it finds the
// `cloud {}` / `backend "remote" {}` block in each .tf file and replaces it
// with the backend block that now reads that workspace's state.
//
// The replacement is byte-range surgery over the hclsyntax AST, not a
// serialize-the-whole-file round trip: everything outside the block comes out
// byte-identical, so comments, alignment, required_providers and the rest of
// the terraform {} block are untouched by construction.
package rewrite

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"

	"github.com/Infra-Dots/tfc-to-bucket/internal/dest"
)

type Status string

const (
	StatusRewritten Status = "rewritten"
	StatusUnchanged Status = "unchanged"
	StatusAmbiguous Status = "ambiguous"
	StatusSkipped   Status = "skipped"
	StatusFailed    Status = "failed"
)

// Result is one file's outcome. Diff is set only for a rewrite.
type Result struct {
	Path      string `json:"path"`
	Workspace string `json:"workspace,omitempty"`
	Status    Status `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Diff      string `json:"diff,omitempty"`
}

type Options struct {
	Dir          string
	Organization string

	// Targets maps a workspace name to the backend that now reads its state.
	// A workspace missing from this map is never written into code — that is
	// how a failed or filtered-out upload stops the rewrite.
	Targets map[string]dest.Backend

	DryRun bool
	Force  bool
	Logf   func(format string, args ...any)
}

var skipDirs = map[string]bool{".git": true, ".terraform": true, "vendor": true, "node_modules": true}

// Run walks Dir and returns one Result per .tf file it considered.
func Run(o Options) ([]Result, error) {
	info, err := os.Stat(o.Dir)
	if err != nil {
		return nil, fmt.Errorf("rewrite %s: %w", o.Dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("rewrite %s: not a directory", o.Dir)
	}
	if !o.DryRun && !o.Force && !underGit(o.Dir) {
		return nil, fmt.Errorf("rewrite %s: not inside a git repository — there would be no way to undo these edits. "+
			"Re-run with --dry-run to see the diff, or --force to edit anyway", o.Dir)
	}

	var results []Result
	err = filepath.WalkDir(o.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".tf" {
			return nil
		}
		r := o.file(path)
		results = append(results, r)
		if o.Logf != nil {
			if r.Reason != "" {
				o.Logf("rewrite: %s %s (%s)", r.Status, path, r.Reason)
			} else {
				o.Logf("rewrite: %s %s", r.Status, path)
			}
		}
		return nil
	})
	if err != nil {
		return results, fmt.Errorf("rewrite %s: %w", o.Dir, err)
	}
	return results, nil
}

func (o Options) file(path string) Result {
	res := Result{Path: path}
	src, err := os.ReadFile(path)
	if err != nil {
		res.Status, res.Reason = StatusFailed, err.Error()
		return res
	}
	f, diags := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
	if diags.HasErrors() {
		res.Status, res.Reason = StatusSkipped, "does not parse as HCL: "+diags.Error()
		return res
	}
	body, ok := f.Body.(*hclsyntax.Body)
	if !ok {
		res.Status, res.Reason = StatusSkipped, "unexpected body type"
		return res
	}

	blocks := cloudBlocks(body)
	if len(blocks) == 0 {
		// No TFC block. Either this file already points at the destination
		// (a re-run) or it is none of our business.
		if ws, ok := matchesTarget(body, o.Targets); ok {
			res.Status, res.Workspace = StatusUnchanged, ws
			return res
		}
		res.Status, res.Reason = StatusSkipped, `no cloud {} or backend "remote" {} block`
		return res
	}
	if len(blocks) > 1 {
		res.Status, res.Reason = StatusAmbiguous, "more than one cloud/remote block in one file"
		return res
	}
	blk := blocks[0]

	if org := literalString(blk.Body, "organization"); org != "" && o.Organization != "" && org != o.Organization {
		res.Status, res.Reason = StatusSkipped, fmt.Sprintf("block targets organization %q, not %q", org, o.Organization)
		return res
	}

	ws, status, reason := workspaceName(blk)
	if ws == "" {
		res.Status, res.Reason = status, reason
		return res
	}
	res.Workspace = ws

	target, ok := o.Targets[ws]
	if !ok {
		res.Status, res.Reason = StatusSkipped, fmt.Sprintf("workspace %q has no migrated state to point at", ws)
		return res
	}

	// Everything outside [TypeRange.Start, CloseBraceRange.End) is preserved
	// exactly as the user wrote it.
	start, end := blk.TypeRange.Start.Byte, blk.CloseBraceRange.End.Byte
	indent := indentAt(src, start)
	// src[:start] already carries the block's own indent, so the rendered
	// first line must not repeat it.
	block := strings.TrimPrefix(target.Render(indent), indent)
	out := make([]byte, 0, len(src))
	out = append(out, src[:start]...)
	out = append(out, block...)
	out = append(out, src[end:]...)

	if bytes.Equal(out, src) {
		res.Status = StatusUnchanged
		return res
	}
	res.Diff = unifiedDiff(path, src, out)
	if o.DryRun {
		res.Status = StatusRewritten
		return res
	}
	if err := writeFile(path, out); err != nil {
		res.Status, res.Reason, res.Diff = StatusFailed, err.Error(), ""
		return res
	}
	res.Status = StatusRewritten
	return res
}

// cloudBlocks returns the TFC-pointing blocks inside every terraform {} block.
func cloudBlocks(body *hclsyntax.Body) []*hclsyntax.Block {
	var out []*hclsyntax.Block
	for _, tb := range body.Blocks {
		if tb.Type != "terraform" {
			continue
		}
		for _, b := range tb.Body.Blocks {
			if b.Type == "cloud" || (b.Type == "backend" && len(b.Labels) == 1 && b.Labels[0] == "remote") {
				out = append(out, b)
			}
		}
	}
	return out
}

// workspaceName reads which workspace the block names. prefix/tags select many
// workspaces at once, so no single backend key exists for them.
func workspaceName(blk *hclsyntax.Block) (name string, status Status, reason string) {
	var wsBlocks []*hclsyntax.Block
	for _, b := range blk.Body.Blocks {
		if b.Type == "workspaces" {
			wsBlocks = append(wsBlocks, b)
		}
	}
	switch len(wsBlocks) {
	case 0:
		return "", StatusSkipped, "the block has no workspaces {} — nothing in the file says which workspace it is"
	case 1:
	default:
		return "", StatusAmbiguous, "more than one workspaces {} block"
	}
	wb := wsBlocks[0]
	for _, attr := range []string{"prefix", "tags"} {
		if _, ok := wb.Body.Attributes[attr]; ok {
			return "", StatusAmbiguous, fmt.Sprintf("workspaces { %s } selects many workspaces, so no single backend key exists", attr)
		}
	}
	if n := literalString(wb.Body, "name"); n != "" {
		return n, "", ""
	}
	return "", StatusAmbiguous, "workspaces { name } is missing or not a literal string"
}

// matchesTarget reports whether an existing backend block already points at
// one of the targets, which makes a re-run a no-op.
func matchesTarget(body *hclsyntax.Body, targets map[string]dest.Backend) (string, bool) {
	for _, tb := range body.Blocks {
		if tb.Type != "terraform" {
			continue
		}
		for _, b := range tb.Body.Blocks {
			if b.Type != "backend" || len(b.Labels) != 1 {
				continue
			}
			for ws, target := range targets {
				if b.Labels[0] != target.Type {
					continue
				}
				same := true
				for name, want := range target.Ident() {
					if literalString(b.Body, name) != want {
						same = false
						break
					}
				}
				if same {
					return ws, true
				}
			}
		}
	}
	return "", false
}

func literalString(body *hclsyntax.Body, name string) string {
	attr, ok := body.Attributes[name]
	if !ok {
		return ""
	}
	v, diags := attr.Expr.Value(nil)
	if diags.HasErrors() || v.IsNull() || !v.Type().Equals(cty.String) {
		return ""
	}
	return v.AsString()
}

// indentAt returns the whitespace between the start of the line and pos, or ""
// when anything else precedes the block on its line.
func indentAt(src []byte, pos int) string {
	lineStart := bytes.LastIndexByte(src[:pos], '\n') + 1
	prefix := src[lineStart:pos]
	if strings.TrimLeft(string(prefix), " \t") != "" {
		return ""
	}
	return string(prefix)
}

// writeFile replaces path atomically, keeping its mode, so an interrupted run
// cannot leave a half-written source file behind.
func writeFile(path string, content []byte) error {
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tfc-to-bucket-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func underGit(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for {
		if _, err := os.Stat(filepath.Join(abs, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return false
		}
		abs = parent
	}
}

// unifiedDiff renders the single changed region as one unified-diff hunk.
func unifiedDiff(name string, a, b []byte) string {
	al, bl := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
	p := 0
	for p < len(al) && p < len(bl) && al[p] == bl[p] {
		p++
	}
	s := 0
	for s < len(al)-p && s < len(bl)-p && al[len(al)-1-s] == bl[len(bl)-1-s] {
		s++
	}
	const ctx = 3
	from := max(0, p-ctx)
	toA, toB := min(len(al), len(al)-s+ctx), min(len(bl), len(bl)-s+ctx)

	var sb strings.Builder
	fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", name, name)
	fmt.Fprintf(&sb, "@@ -%d,%d +%d,%d @@\n", from+1, toA-from, from+1, toB-from)
	for _, l := range al[from:p] {
		sb.WriteString(" " + l + "\n")
	}
	for _, l := range al[p : len(al)-s] {
		sb.WriteString("-" + l + "\n")
	}
	for _, l := range bl[p : len(bl)-s] {
		sb.WriteString("+" + l + "\n")
	}
	for _, l := range al[len(al)-s : toA] {
		sb.WriteString(" " + l + "\n")
	}
	return sb.String()
}
