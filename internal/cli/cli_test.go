package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/config"
)

// fake is a Flux instance: manifest, actions and MCP endpoints.
type fake struct {
	t        *testing.T
	mu       sync.Mutex
	manifest map[string]any
	etag     string
	tools    map[string][]map[string]any // MCP path -> tools
	calls    []string                    // "METHOD path [tool]"
	lastBody map[string]any
	failList bool // tools/list answers 500
	srv      *httptest.Server
}

func newFake(t *testing.T, actions []map[string]any, tools map[string][]map[string]any) *fake {
	f := &fake{t: t, tools: tools}
	f.setManifest(actions)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) setManifest(actions []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var servers []map[string]string
	for p := range f.tools {
		name := filepath.Base(p)
		if p == "/nuxbe-mcp" {
			name = "nuxbe"
		}
		servers = append(servers, map[string]string{"name": name, "path": p})
	}
	b, _ := json.Marshal([]any{actions, servers})
	f.etag = `"` + string(rune('a'+len(b)%26)) + "-" + itoa(len(b)) + `"`
	f.manifest = map[string]any{"manifest_version": 1, "hash": f.etag, "actions": actions, "mcp_servers": servers}
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func (f *fake) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer secret" {
		w.WriteHeader(401)
		return
	}
	body := map[string]any{}
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &body)
	f.lastBody = body
	call := r.Method + " " + r.URL.Path
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/api/cli/manifest" && f.manifest == nil:
		w.WriteHeader(404)
	case r.URL.Path == "/api/cli/manifest":
		if r.Header.Get("If-None-Match") == f.etag {
			f.calls = append(f.calls, call+" 304")
			w.WriteHeader(304)
			return
		}
		f.calls = append(f.calls, call)
		w.Header().Set("ETag", f.etag)
		_ = json.NewEncoder(w).Encode(f.manifest)
	case strings.HasPrefix(r.URL.Path, "/api/cli/actions/"):
		f.calls = append(f.calls, call)
		if strings.HasSuffix(r.URL.Path, "/validate") {
			_, _ = w.Write([]byte(`{"message":"valid"}`))
			return
		}
		_, _ = w.Write([]byte(`{"message":"success","data":{"id":7,"name":"Example"}}`))
	case f.tools[r.URL.Path] != nil:
		method, _ := body["method"].(string)
		id := body["id"]
		switch method {
		case "tools/list":
			if f.failList {
				w.WriteHeader(500)
				return
			}
			f.calls = append(f.calls, call+" tools/list")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"tools": f.tools[r.URL.Path]}})
		case "tools/call":
			params := body["params"].(map[string]any)
			f.calls = append(f.calls, call+" "+params["name"].(string))
			text := `{"success":true,"data":[{"id":1,"name":"First","state":"open"},{"id":2,"name":"Second","state":"done"}]}`
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
				"content": []map[string]string{{"type": "text", "text": text}}, "isError": false}})
		}
	default:
		w.WriteHeader(404)
	}
}

func tool(name string, readOnly bool, props map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	t := map[string]any{"name": name, "description": name + " tool", "inputSchema": schema, "annotations": map[string]any{}}
	if readOnly {
		t["annotations"] = map[string]any{"readOnlyHint": true}
	}
	return t
}

func coreTools() []map[string]any {
	return []map[string]any{tool("database-query", true, map[string]any{"query": map[string]any{"type": "string"}}, "query")}
}

// env gives each test its own config, cache and keychain.
func env(t *testing.T, profiles map[string]*fake) {
	t.Helper()
	keyring.MockInit()
	dir := t.TempDir()
	t.Setenv("NUXBE_CONFIG_DIR", filepath.Join(dir, "cfg"))
	t.Setenv("NUXBE_CACHE_DIR", filepath.Join(dir, "cache"))
	t.Setenv("NUXBE_TOKEN", "")
	t.Setenv("NUXBE_INSTANCE", "")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "beta"} {
		f, ok := profiles[name]
		if !ok {
			continue
		}
		if err := cfg.Set(name, f.srv.URL); err != nil {
			t.Fatal(err)
		}
		if err := config.SetToken(name, "secret"); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	err := Run(context.Background(), &App{Version: "test", Out: &out, Err: &errb, In: strings.NewReader("")}, args)
	return out.String() + errb.String(), err
}

func twoInstances(t *testing.T) (*fake, *fake) {
	a := newFake(t,
		[]map[string]any{{"name": "ticket.update", "description": "update ticket", "models": []string{"Ticket"},
			"schema": map[string]any{"type": "object", "required": []string{"id"}, "properties": map[string]any{
				"id": map[string]any{"type": "integer", "x-model": "Ticket"}, "state": map[string]any{"type": []string{"string", "null"}}}}}},
		map[string][]map[string]any{
			"/nuxbe-mcp":         coreTools(),
			"/nuxbe-mcp/tickets": {tool("list-tickets", true, map[string]any{"state": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer"}}), tool("close-ticket", false, map[string]any{"id": map[string]any{"type": "integer"}}, "id")},
		})
	b := newFake(t,
		[]map[string]any{{"name": "product.create", "description": "create product", "models": []string{"Product"}, "schema": map[string]any{"type": "object"}}},
		map[string][]map[string]any{
			"/nuxbe-mcp":          coreTools(),
			"/nuxbe-mcp/products": {tool("search-products", true, map[string]any{"search": map[string]any{"type": "string"}})},
		})
	env(t, map[string]*fake{"alpha": a, "beta": b})
	return a, b
}

func TestInstancesWithDifferentPackagesGetDifferentCommands(t *testing.T) {
	twoInstances(t)

	out, err := run(t, "-i", "alpha", "tickets", "list-tickets", "--state", "open")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "First") || !strings.Contains(out, "STATE") {
		t.Fatalf("table expected, got:\n%s", out)
	}

	if out, err := run(t, "-i", "beta", "tickets", "list-tickets"); err == nil {
		t.Fatalf("beta has no tickets endpoint, got:\n%s", out)
	}
	if _, err := run(t, "-i", "beta", "products", "search-products", "--search", "x"); err != nil {
		t.Fatal(err)
	}

	out, _ = run(t, "-i", "alpha", "action", "--help")
	if !strings.Contains(out, "ticket.update") || strings.Contains(out, "product.create") {
		t.Fatalf("alpha actions wrong:\n%s", out)
	}
	out, _ = run(t, "-i", "beta", "action", "--help")
	if strings.Contains(out, "ticket.update") || !strings.Contains(out, "product.create") {
		t.Fatalf("beta actions wrong:\n%s", out)
	}
}

func TestManifestIsRevalidatedWithETag(t *testing.T) {
	a, _ := twoInstances(t)
	for i := 0; i < 3; i++ {
		if _, err := run(t, "-i", "alpha", "tickets", "list-tickets"); err != nil {
			t.Fatal(err)
		}
	}
	if n := a.count("GET /api/cli/manifest 304"); n != 2 {
		t.Fatalf("want 2 conditional hits, got %d (%v)", n, a.calls)
	}
	if n := a.count("POST /nuxbe-mcp/tickets tools/list"); n != 1 {
		t.Fatalf("tools fetched %d times, want once", n)
	}
}

func TestUnknownCommandReloadsOnce(t *testing.T) {
	a, _ := twoInstances(t)
	if _, err := run(t, "-i", "alpha", "tickets", "list-tickets"); err != nil {
		t.Fatal(err)
	}
	// The instance gets a new tool without the manifest changing.
	a.mu.Lock()
	a.tools["/nuxbe-mcp/tickets"] = append(a.tools["/nuxbe-mcp/tickets"], tool("list-ticket-types", true, nil))
	a.mu.Unlock()

	if out, err := run(t, "-i", "alpha", "tickets", "list-ticket-types"); err != nil {
		t.Fatal(err, out)
	}
	if _, err := run(t, "-i", "alpha", "tickets", "does-not-exist"); err == nil {
		t.Fatal("unknown command must fail")
	}
}

func TestWritingToolNeedsYes(t *testing.T) {
	a, _ := twoInstances(t)
	out, err := run(t, "-i", "alpha", "tickets", "close-ticket", "--id", "5")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Preview") || a.count("POST /nuxbe-mcp/tickets close-ticket") != 0 {
		t.Fatalf("no preview or call sent:\n%s", out)
	}
	if _, err := run(t, "-i", "alpha", "tickets", "close-ticket", "--id", "5", "--yes"); err != nil {
		t.Fatal(err)
	}
	if a.count("POST /nuxbe-mcp/tickets close-ticket") != 1 {
		t.Fatal("tool not called with --yes")
	}
	args := a.lastBody["params"].(map[string]any)["arguments"].(map[string]any)
	if args["id"] != float64(5) {
		t.Fatalf("id must be sent as integer, got %#v", args["id"])
	}
	if _, err := run(t, "-i", "alpha", "tickets", "close-ticket"); err == nil || !strings.Contains(err.Error(), "--id") {
		t.Fatalf("missing required flag must fail, got %v", err)
	}
}

func TestActionValidatesWithoutYes(t *testing.T) {
	a, _ := twoInstances(t)
	out, err := run(t, "-i", "alpha", "action", "ticket.update", "--id", "3", "--state", "null")
	if err != nil {
		t.Fatal(err, out)
	}
	if a.count("POST /api/cli/actions/ticket.update/validate") != 1 || a.count("POST /api/cli/actions/ticket.update") != 1 {
		t.Fatalf("want validate only, got %v", a.calls)
	}
	if v, ok := a.lastBody["state"]; !ok || v != nil {
		t.Fatalf("state must be sent as null, got %#v", a.lastBody)
	}
	if _, err := run(t, "-i", "alpha", "action", "ticket.update", "--id", "3", "--yes"); err != nil {
		t.Fatal(err)
	}
	if a.count("POST /api/cli/actions/ticket.update") != 2 {
		t.Fatalf("execute not called: %v", a.calls)
	}
	// Generic fallback for actions the manifest does not list.
	if _, err := run(t, "-i", "alpha", "action", "custom.thing", "--data", `{"x":1}`, "--yes"); err != nil {
		t.Fatal(err)
	}
	if a.count("POST /api/cli/actions/custom.thing") != 1 || a.lastBody["x"] != float64(1) {
		t.Fatalf("generic action not sent: %v %v", a.calls, a.lastBody)
	}
}

func TestQueryAllInstancesJSON(t *testing.T) {
	twoInstances(t)
	out, err := run(t, "--all", "--json", "query", "SELECT 1")
	if err != nil {
		t.Fatal(err, out)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err, out)
	}
	if m["alpha"] == nil || m["beta"] == nil {
		t.Fatalf("both instances expected: %s", out)
	}
}

func TestQueryTableKeepsColumnOrder(t *testing.T) {
	twoInstances(t)
	out, err := run(t, "-i", "beta", "query", "SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	first := strings.SplitN(out, "\n", 2)[0]
	if strings.Join(strings.Fields(first), " ") != "ID NAME STATE" {
		t.Fatalf("header %q", first)
	}
}

func TestBrowserLogin(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	t.Setenv("NUXBE_CONFIG_DIR", dir)
	t.Setenv("NUXBE_CACHE_DIR", dir)
	t.Setenv("NUXBE_TOKEN", "")

	var challenge, redirect string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/register":
			_, _ = w.Write([]byte(`{"client_id":"flux_test"}`))
		case "/oauth/authorize":
			q := r.URL.Query()
			challenge, redirect = q.Get("code_challenge"), q.Get("redirect_uri")
			http.Redirect(w, r, redirect+"?code=abc&state="+q.Get("state"), http.StatusFound)
		case "/oauth/token":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["code"] != "abc" || b["code_verifier"] == "" || b["redirect_uri"] != redirect || challenge == "" {
				w.WriteHeader(400)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"1|tok","token_type":"Bearer"}`))
		case "/api/auth/token/validate":
			if r.Header.Get("Authorization") != "Bearer 1|tok" {
				w.WriteHeader(401)
			}
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	app := &App{Version: "test", Out: &out, Err: io.Discard, OpenBrowser: func(u string) error {
		go func() {
			resp, err := http.Get(u)
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}}
	if err := Run(context.Background(), app, []string{"login", "demo", "--url", srv.URL}); err != nil {
		t.Fatal(err)
	}
	if tok, _ := config.Token("demo"); tok != "1|tok" {
		t.Fatalf("token not stored: %q", tok)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if strings.Contains(string(b), "tok") {
		t.Fatal("token must not be in the config file")
	}
}

func TestInstanceWithoutManifestFallsBackToCoreEndpoint(t *testing.T) {
	f := newFake(t, nil, map[string][]map[string]any{"/nuxbe-mcp": coreTools()})
	f.manifest = nil
	env(t, map[string]*fake{"alpha": f})
	out, err := run(t, "core", "database-query", "--query", "SELECT 1")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "Second") {
		t.Fatalf("rows expected:\n%s", out)
	}
	out, err = run(t, "refresh")
	if err != nil || !strings.Contains(out, "no manifest package") {
		t.Fatalf("refresh should report the missing package: %v\n%s", err, out)
	}
}
