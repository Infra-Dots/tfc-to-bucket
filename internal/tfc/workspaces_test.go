package tfc

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
)

func TestSelectWorkspaces(t *testing.T) {
	all := []Workspace{
		{ID: "1", Name: "prod-network"},
		{ID: "2", Name: "prod-compute"},
		{ID: "3", Name: "staging-network"},
		{ID: "4", Name: "dev-network"},
	}

	cases := []struct {
		name     string
		exact    []string
		prefixes []string
		want     []string
	}{
		{"no filter returns all", nil, nil, []string{"prod-network", "prod-compute", "staging-network", "dev-network"}},
		{"single exact name", []string{"prod-network"}, nil, []string{"prod-network"}},
		{"multiple exact names", []string{"prod-network", "dev-network"}, nil, []string{"prod-network", "dev-network"}},
		{"single prefix", nil, []string{"prod-"}, []string{"prod-network", "prod-compute"}},
		{"multiple prefixes", nil, []string{"prod-", "dev-"}, []string{"prod-network", "prod-compute", "dev-network"}},
		{"exact and prefix union", []string{"staging-network"}, []string{"dev-"}, []string{"staging-network", "dev-network"}},
		{"overlap is not duplicated", []string{"prod-network"}, []string{"prod-"}, []string{"prod-network", "prod-compute"}},
		{"unmatched returns empty", []string{"nonexistent"}, []string{"nope-"}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := selectWorkspaces(all, tc.exact, tc.prefixes)
			names := make([]string, len(got))
			for i, w := range got {
				names[i] = w.Name
			}
			if !reflect.DeepEqual(names, tc.want) && (len(names) != 0 || len(tc.want) != 0) {
				t.Errorf("got %v, want %v", names, tc.want)
			}
		})
	}
}

// rewriteTransport sends every request to the test server, whatever host the
// client built into the URL.
type rewriteTransport struct{ base *url.URL }

func (t rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	c.URL.Scheme, c.URL.Host = t.base.Scheme, t.base.Host
	return http.DefaultTransport.RoundTrip(c)
}

// TestClient returns a client pointed at srv, and the token it must send.
func testClient(t *testing.T, srv *httptest.Server, cfg Config) *Client {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Token, cfg.Organization, cfg.Host = "tok", "acme", "tfe.example.com"
	cfg.HTTPClient = &http.Client{Transport: rewriteTransport{u}}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestWorkspacesPaginatesAndInlinesStateVersion(t *testing.T) {
	var gotAuth, gotInclude string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotInclude = r.URL.Query().Get("include")
		switch r.URL.Query().Get("page[number]") {
		case "1":
			_, _ = fmt.Fprint(w, `{
			  "data": [
			    {"id":"ws-1","attributes":{"name":"prod-network"},"relationships":{"current-state-version":{"data":{"id":"sv-1"}}}},
			    {"id":"ws-2","attributes":{"name":"fresh"},"relationships":{"current-state-version":{"data":null}}}
			  ],
			  "included": [
			    {"id":"sv-1","type":"state-versions","attributes":{"hosted-state-download-url":"https://archivist/sv-1","serial":12,"lineage":"abc","terraform-version":"1.9.8"}}
			  ],
			  "meta": {"pagination": {"next-page": 2}}
			}`)
		default:
			_, _ = fmt.Fprint(w, `{
			  "data": [{"id":"ws-3","attributes":{"name":"staging"},"relationships":{"current-state-version":{"data":{"id":"sv-3"}}}}],
			  "included": [{"id":"sv-3","type":"state-versions","attributes":{"hosted-state-download-url":"https://archivist/sv-3","serial":3,"lineage":"def"}}],
			  "meta": {"pagination": {"next-page": null}}
			}`)
		}
	}))
	defer srv.Close()

	got, err := testClient(t, srv, Config{}).Workspaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d workspaces across both pages, want 3: %+v", len(got), got)
	}
	if gotAuth != "Bearer tok" {
		t.Errorf("Authorization = %q, want Bearer tok", gotAuth)
	}
	if gotInclude != "current_state_version" {
		t.Errorf("include = %q — without it every workspace costs an extra GET", gotInclude)
	}
	if got[0].Serial != 12 || got[0].Lineage != "abc" || got[0].TerraformVersion != "1.9.8" {
		t.Errorf("state version attributes not read: %+v", got[0])
	}
	if got[0].DownloadURL != "https://archivist/sv-1" {
		t.Errorf("DownloadURL = %q", got[0].DownloadURL)
	}
	// A workspace that was never applied is returned, not dropped: the report
	// says so instead of the run going quiet.
	if got[1].Name != "fresh" || got[1].DownloadURL != "" {
		t.Errorf("workspace with no state version = %+v", got[1])
	}
}

func TestDownloadSendsBearerToken(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = fmt.Fprint(w, `{"version":4}`)
	}))
	defer srv.Close()

	c := testClient(t, srv, Config{})
	rc, err := c.Download(context.Background(), Workspace{Name: "x", DownloadURL: srv.URL + "/archivist/sv-1"})
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if auth != "Bearer tok" {
		t.Errorf("archivist Authorization = %q, want Bearer tok (it 401s without)", auth)
	}
}

func TestNewRequiresTokenAndOrg(t *testing.T) {
	if _, err := New(Config{Organization: "acme"}); err == nil {
		t.Error("missing token accepted")
	}
	if _, err := New(Config{Token: "t"}); err == nil {
		t.Error("missing organization accepted")
	}
	c, err := New(Config{Token: "t", Organization: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Host() != DefaultHost {
		t.Errorf("default host = %q, want %q", c.Host(), DefaultHost)
	}
}
