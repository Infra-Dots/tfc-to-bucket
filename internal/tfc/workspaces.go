// Package tfc reads workspaces and their current state from Terraform Cloud
// or Terraform Enterprise.
//
// Ported from drifthound's internal/state/tfcsource, minus the state.Source /
// Ref / Loader indirection it needs to feed a diff engine.
package tfc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// DefaultHost is the SaaS host. TFE installs pass their own via Config.Host.
const DefaultHost = "app.terraform.io"

// Config controls a Terraform Cloud / Enterprise client. Token and
// Organization are required; an empty Host defaults to DefaultHost. When both
// Workspaces and Prefixes are empty every workspace in the org is included;
// otherwise the union of (exact name in Workspaces) and (name starts with any
// entry in Prefixes) is selected.
type Config struct {
	Host         string
	Token        string
	Organization string

	Workspaces []string
	Prefixes   []string

	HTTPClient *http.Client

	// Logf, when set, receives progress messages. The CLI wires this to
	// stderr so JSON output on stdout stays clean. nil = silent.
	Logf func(format string, args ...any)

	// Debugf, when set, receives the URL of every request made. nil = silent.
	Debugf func(format string, args ...any)
}

type Client struct {
	cfg    Config
	client *http.Client
}

// Workspace is one TFC workspace plus the attributes of its current state
// version. DownloadURL is empty when the workspace has never been applied.
type Workspace struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	DownloadURL      string `json:"-"`
	Serial           int64  `json:"serial"`
	Lineage          string `json:"lineage"`
	TerraformVersion string `json:"terraform_version"`
}

func New(cfg Config) (*Client, error) {
	if cfg.Token == "" {
		return nil, fmt.Errorf("tfc: token is required (--tfc-token, TFC_TOKEN/TFE_TOKEN, or ~/.terraform.d/credentials.tfrc.json)")
	}
	if cfg.Organization == "" {
		return nil, fmt.Errorf("tfc: organization is required (--tfc-org)")
	}
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	return &Client{cfg: cfg, client: client}, nil
}

func (c *Client) Host() string { return c.cfg.Host }

// Workspaces returns the selected workspaces, including any without a current
// state version — the caller reports those rather than dropping them silently.
func (c *Client) Workspaces(ctx context.Context) ([]Workspace, error) {
	c.logf("tfc: listing workspaces in %s", c.cfg.Organization)
	candidates, err := c.discoverCandidates(ctx)
	if err != nil {
		return nil, err
	}
	// selectWorkspaces enforces strict prefix / exact-match correctness over
	// what the API's substring search returns.
	selected := selectWorkspaces(candidates, c.cfg.Workspaces, c.cfg.Prefixes)
	c.logf("tfc: found %d workspace(s), %d selected after filters", len(candidates), len(selected))
	return selected, nil
}

// Download streams the raw state blob. Callers must Close the reader and must
// not re-encode the bytes: serial and lineage have to survive verbatim.
func (c *Client) Download(ctx context.Context, w Workspace) (io.ReadCloser, error) {
	if w.DownloadURL == "" {
		return nil, fmt.Errorf("tfc: workspace %s has no current state version", w.Name)
	}
	c.debugf("tfc: GET %s", w.DownloadURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.DownloadURL, nil)
	if err != nil {
		return nil, err
	}
	// The archivist URL needs the same bearer token as the API — calling it
	// unauthenticated returns 401.
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tfc: download state for %s: %w", w.Name, err)
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("tfc: download state for %s: HTTP %d", w.Name, resp.StatusCode)
	}
	return resp.Body, nil
}

func (c *Client) logf(format string, args ...any) {
	if c.cfg.Logf != nil {
		c.cfg.Logf(format, args...)
	}
}

func (c *Client) debugf(format string, args ...any) {
	if c.cfg.Debugf != nil {
		c.cfg.Debugf(format, args...)
	}
}

// discoverCandidates returns the candidate set the API knows about. With no
// filters it's a single full list; with filters it issues one search per
// prefix / exact name and dedupes by workspace ID, mirroring the search[name]
// pattern used by TFC's own list endpoint.
func (c *Client) discoverCandidates(ctx context.Context) ([]Workspace, error) {
	if len(c.cfg.Workspaces) == 0 && len(c.cfg.Prefixes) == 0 {
		return c.listWorkspaces(ctx, "")
	}

	seen := make(map[string]Workspace)
	var order []string
	for _, term := range append(append([]string{}, c.cfg.Prefixes...), c.cfg.Workspaces...) {
		c.logf("tfc: searching workspaces matching %q", term)
		page, err := c.listWorkspaces(ctx, term)
		if err != nil {
			return nil, err
		}
		for _, w := range page {
			if _, dup := seen[w.ID]; !dup {
				order = append(order, w.ID)
			}
			seen[w.ID] = w
		}
	}

	out := make([]Workspace, 0, len(seen))
	for _, id := range order {
		out = append(out, seen[id])
	}
	return out, nil
}

// listWorkspaces requests workspaces with their current state version inlined
// via include=current_state_version, so callers never have to make a
// follow-up GET /workspaces/{id}/current-state-version per workspace.
func (c *Client) listWorkspaces(ctx context.Context, search string) ([]Workspace, error) {
	var out []Workspace
	page := 1
	for {
		u := fmt.Sprintf("https://%s/api/v2/organizations/%s/workspaces?page[number]=%d&page[size]=100&include=current_state_version",
			c.cfg.Host, url.PathEscape(c.cfg.Organization), page)
		if search != "" {
			u += "&search[name]=" + url.QueryEscape(search)
		}
		resp, err := c.doAuthed(ctx, http.MethodGet, u)
		if err != nil {
			return nil, err
		}
		var body struct {
			Data []struct {
				ID         string `json:"id"`
				Attributes struct {
					Name string `json:"name"`
				} `json:"attributes"`
				Relationships struct {
					CurrentStateVersion struct {
						Data *struct {
							ID string `json:"id"`
						} `json:"data"`
					} `json:"current-state-version"`
				} `json:"relationships"`
			} `json:"data"`
			Included []struct {
				ID         string `json:"id"`
				Type       string `json:"type"`
				Attributes struct {
					DownloadURL      string `json:"hosted-state-download-url"`
					Serial           int64  `json:"serial"`
					Lineage          string `json:"lineage"`
					TerraformVersion string `json:"terraform-version"`
				} `json:"attributes"`
			} `json:"included"`
			Meta struct {
				Pagination struct {
					NextPage *int `json:"next-page"`
				} `json:"pagination"`
			} `json:"meta"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("tfc: decode workspaces: %w", err)
		}

		type stateVersion struct {
			url, lineage, tfVersion string
			serial                  int64
		}
		byStateID := make(map[string]stateVersion, len(body.Included))
		for _, inc := range body.Included {
			if inc.Type == "state-versions" {
				byStateID[inc.ID] = stateVersion{
					url:       inc.Attributes.DownloadURL,
					lineage:   inc.Attributes.Lineage,
					tfVersion: inc.Attributes.TerraformVersion,
					serial:    inc.Attributes.Serial,
				}
			}
		}

		for _, d := range body.Data {
			w := Workspace{ID: d.ID, Name: d.Attributes.Name}
			if ref := d.Relationships.CurrentStateVersion.Data; ref != nil {
				sv := byStateID[ref.ID]
				w.DownloadURL, w.Lineage, w.TerraformVersion, w.Serial = sv.url, sv.lineage, sv.tfVersion, sv.serial
			}
			out = append(out, w)
		}
		if body.Meta.Pagination.NextPage == nil {
			return out, nil
		}
		page = *body.Meta.Pagination.NextPage
	}
}

// selectWorkspaces returns the union of workspaces matched by either the
// exact-name set or any of the prefixes. When both filters are empty it
// returns all workspaces unchanged.
func selectWorkspaces(all []Workspace, exact, prefixes []string) []Workspace {
	if len(exact) == 0 && len(prefixes) == 0 {
		return all
	}
	exactSet := make(map[string]struct{}, len(exact))
	for _, e := range exact {
		exactSet[e] = struct{}{}
	}
	var out []Workspace
	for _, w := range all {
		if _, ok := exactSet[w.Name]; ok {
			out = append(out, w)
			continue
		}
		for _, p := range prefixes {
			if strings.HasPrefix(w.Name, p) {
				out = append(out, w)
				break
			}
		}
	}
	return out
}

func (c *Client) doAuthed(ctx context.Context, method, u string) (*http.Response, error) {
	c.debugf("tfc: %s %s", method, u)
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	req.Header.Set("Content-Type", "application/vnd.api+json")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tfc: request %s: %w", u, err)
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return nil, fmt.Errorf("tfc: %s HTTP %d: %s", u, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp, nil
}
