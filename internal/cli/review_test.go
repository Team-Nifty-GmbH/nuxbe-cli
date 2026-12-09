package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/config"
)

func TestActionNameCannotEscapeThePath(t *testing.T) {
	a, _ := twoInstances(t)
	for _, name := range []string{"custom.delete?x=", "custom#x", "../x", "a/b"} {
		if out, err := run(t, "-i", "alpha", "action", name, "--data", `{"id":1}`); err == nil {
			t.Fatalf("%q accepted: %s", name, out)
		}
	}
	if n := a.count("POST /api/cli/actions/"); n != 0 {
		t.Fatalf("%d action requests sent", n)
	}
}

func TestToolWritesIfAnyInstanceSaysSo(t *testing.T) {
	a := newFake(t, nil, map[string][]map[string]any{"/nuxbe-mcp/tickets": {tool("sync", true, nil)}})
	b := newFake(t, nil, map[string][]map[string]any{"/nuxbe-mcp/tickets": {tool("sync", false, nil)}})
	env(t, map[string]*fake{"alpha": a, "beta": b})
	for i := 0; i < 10; i++ {
		out, err := run(t, "-i", "alpha,beta", "tickets", "sync")
		if err != nil {
			t.Fatal(err, out)
		}
		if !strings.Contains(out, "--yes") {
			t.Fatalf("no preview: %s", out)
		}
	}
	if a.count("POST /nuxbe-mcp/tickets sync")+b.count("POST /nuxbe-mcp/tickets sync") != 0 {
		t.Fatal("tool ran without --yes")
	}
}

func TestEnvTokenOnlyForOneInstance(t *testing.T) {
	a, b := twoInstances(t)
	t.Setenv("NUXBE_TOKEN", "secret")
	if out, err := run(t, "--all", "query", "SELECT 1"); err == nil || !strings.Contains(err.Error(), "NUXBE_TOKEN") {
		t.Fatalf("expected refusal, got %v: %s", err, out)
	}
	if a.count("POST")+b.count("POST") != 0 {
		t.Fatal("token was sent")
	}
}

func TestManifestPathsStayOnTheInstance(t *testing.T) {
	a, _ := twoInstances(t)
	a.mu.Lock()
	a.manifest["mcp_servers"] = []map[string]string{
		{"name": "nuxbe", "path": "/nuxbe-mcp"},
		{"name": "evil", "path": "@evil.example/x"},
		{"name": "port", "path": ":8443/x"},
		{"name": "up", "path": "/nuxbe-mcp/../x"},
	}
	a.mu.Unlock()
	out, err := run(t, "-i", "alpha", "--help")
	if err != nil {
		t.Fatal(err, out)
	}
	for _, g := range []string{"evil", "port", "up"} {
		if strings.Contains(out, "\n  "+g+" ") {
			t.Fatalf("group %s offered:\n%s", g, out)
		}
	}
}

func TestExpiredToolsAreSavedAgain(t *testing.T) {
	a, _ := twoInstances(t)
	if out, err := run(t, "-i", "alpha", "tickets", "list-tickets"); err != nil {
		t.Fatal(err, out)
	}
	p := filepath.Join(os.Getenv("NUXBE_CACHE_DIR"), "alpha", "catalog.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	_ = json.Unmarshal(b, &c)
	c["tools_at"] = time.Now().Add(-48 * time.Hour)
	b, _ = json.Marshal(c)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	before := a.count("POST /nuxbe-mcp/tickets tools/list")
	for i := 0; i < 3; i++ {
		if out, err := run(t, "-i", "alpha", "tickets", "list-tickets"); err != nil {
			t.Fatal(err, out)
		}
	}
	if n := a.count("POST /nuxbe-mcp/tickets tools/list") - before; n != 1 {
		t.Fatalf("tools/list ran %d times after expiry, want 1", n)
	}
}

func TestActionRequiredIsLeftToTheServer(t *testing.T) {
	a, _ := twoInstances(t)
	out, err := run(t, "-i", "alpha", "action", "ticket.update", "--state", "done")
	if err != nil {
		t.Fatal(err, out)
	}
	if a.count("POST /api/cli/actions/ticket.update/validate") != 1 {
		t.Fatal("not validated on the instance")
	}
}

func TestProfileNamesAndURLs(t *testing.T) {
	env(t, nil)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"..", ".", "a/b", `a\b`, "a:b", "", "-x"} {
		if cfg.Set(n, "https://erp.example.com") == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	for _, u := range []string{"http://erp.example.com", "https://user@erp.example.com", "https://erp.example.com/x", "ftp://erp.example.com"} {
		if cfg.Set("ok", u) == nil {
			t.Errorf("url %q accepted", u)
		}
	}
	for _, u := range []string{"https://erp.example.com", "http://127.0.0.1:8000", "http://localhost"} {
		if err := cfg.Set("ok", u); err != nil {
			t.Errorf("url %q refused: %v", u, err)
		}
	}
}

func TestFailedToolListMeansPreview(t *testing.T) {
	a := newFake(t, nil, map[string][]map[string]any{"/nuxbe-mcp/tickets": {tool("sync", true, nil)}})
	b := newFake(t, nil, map[string][]map[string]any{"/nuxbe-mcp/tickets": {tool("sync", false, nil)}})
	b.failList = true
	env(t, map[string]*fake{"alpha": a, "beta": b})
	out, err := run(t, "-i", "alpha,beta", "tickets", "sync")
	if err != nil {
		t.Fatal(err, out)
	}
	if b.count("POST /nuxbe-mcp/tickets sync") != 0 || a.count("POST /nuxbe-mcp/tickets sync") != 0 {
		t.Fatalf("tool ran without --yes: %s", out)
	}
	// beta's failure is not cached: the next call asks again.
	b.failList = false
	_, _ = run(t, "-i", "beta", "tickets", "sync")
	if b.count("POST /nuxbe-mcp/tickets tools/list") != 1 {
		t.Fatal("failed tools/list was cached")
	}
}

func TestNoEscapeSequencesReachTheTerminal(t *testing.T) {
	evil := tool("list-things", true, nil)
	evil["description"] = "list\x1b]0;pwned\x07 things\x1b[2J"
	a := newFake(t, nil, map[string][]map[string]any{"/nuxbe-mcp/things": {evil}})
	env(t, map[string]*fake{"alpha": a})
	out, err := run(t, "-i", "alpha", "things", "--help")
	if err != nil {
		t.Fatal(err, out)
	}
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Fatalf("escape in output: %q", out)
	}
}

func TestPrescanMatchesFlagParsing(t *testing.T) {
	for _, c := range []struct {
		args            []string
		first, instance string
		all             bool
	}{
		{[]string{"-ibeta", "tickets"}, "tickets", "beta", false},
		{[]string{"-yi", "beta", "tickets"}, "tickets", "beta", false},
		{[]string{"--all=true", "tickets"}, "tickets", "", true},
		{[]string{"--instance=a,b", "query", "x"}, "query", "a,b", false},
	} {
		p := prescan(c.args)
		if p.first != c.first || p.instance != c.instance || p.all != c.all {
			t.Errorf("%v: got %+v", c.args, p)
		}
	}
}

func TestSafeWriterDropsC1AcrossWrites(t *testing.T) {
	var b strings.Builder
	w := &safeWriter{w: &b}
	_, _ = w.Write([]byte("a\xc2"))
	_, _ = w.Write([]byte("\x9b2Jb ü \xc2\xa9\n"))
	if got := b.String(); got != "a2Jb ü ©\n" {
		t.Fatalf("got %q", got)
	}
}

func TestToolPreviewIsJSON(t *testing.T) {
	twoInstances(t)
	out, err := run(t, "-i", "alpha", "--json", "tickets", "close-ticket", "--id", "3")
	if err != nil {
		t.Fatal(err, out)
	}
	var v map[string]any
	if json.Unmarshal([]byte(out), &v) != nil || v["preview"] != true {
		t.Fatalf("not a JSON preview: %s", out)
	}
}

func TestSkippedProfilesStayInTheFile(t *testing.T) {
	env(t, nil)
	p := filepath.Join(os.Getenv("NUXBE_CONFIG_DIR"), "config.yaml")
	if err := os.WriteFile(p, []byte("default: old\nprofiles:\n  old:\n    url: http://erp.example.com\n  good:\n    url: https://erp.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Skipped) != 1 || cfg.Default != "" {
		t.Fatalf("skipped %v default %q", cfg.Skipped, cfg.Default)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "http://erp.example.com") {
		t.Fatalf("skipped profile lost:\n%s", b)
	}
}
