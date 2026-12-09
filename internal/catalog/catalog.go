// Package catalog holds what one instance offers: the actions of its manifest
// and the tools of its MCP endpoints, cached per profile.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/api"
)

// ToolsTTL: tools/list has no ETag, so tools are fetched again when the
// manifest changes, on refresh, or after this long.
const ToolsTTL = 24 * time.Hour

type Action struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Models      []string        `json:"models,omitempty"`
	Permission  *string         `json:"permission,omitempty"`
	Class       string          `json:"class,omitempty"`
	Schema      json.RawMessage `json:"schema,omitempty"`
}

type Server struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type Manifest struct {
	ManifestVersion int      `json:"manifest_version"`
	Hash            string   `json:"hash"`
	FluxVersion     *string  `json:"flux_version"`
	Actions         []Action `json:"actions"`
	MCPServers      []Server `json:"mcp_servers"`
}

type Catalog struct {
	ETag        string                `json:"etag,omitempty"`
	HasManifest bool                  `json:"has_manifest"`
	Manifest    Manifest              `json:"manifest"`
	Tools       map[string][]api.Tool `json:"tools"` // by server name
	ToolsAt     time.Time             `json:"tools_at"`
}

// DefaultServers is what an instance without the manifest package is asked for.
var DefaultServers = []Server{{Name: "nuxbe", Path: "/nuxbe-mcp"}}

func (c *Catalog) Action(name string) *Action {
	for i := range c.Manifest.Actions {
		if c.Manifest.Actions[i].Name == name {
			return &c.Manifest.Actions[i]
		}
	}
	return nil
}

func (c *Catalog) Server(name string) *Server {
	for i := range c.Manifest.MCPServers {
		if c.Manifest.MCPServers[i].Name == name {
			return &c.Manifest.MCPServers[i]
		}
	}
	return nil
}

func path(dir, profile string) string { return filepath.Join(dir, profile, "catalog.json") }

// Cached reads the cache without asking the instance; nil when there is none.
func Cached(dir, profile string) *Catalog {
	b, err := os.ReadFile(path(dir, profile))
	if err != nil {
		return nil
	}
	var c Catalog
	if json.Unmarshal(b, &c) != nil {
		return nil
	}
	c.Manifest.MCPServers = validServers(c.Manifest.MCPServers)
	return &c
}

// validServers drops endpoints whose path is not a plain path on the instance.
func validServers(in []Server) []Server {
	out := in[:0:0]
	for _, s := range in {
		if api.ValidPath(s.Path) && s.Name != "" {
			out = append(out, s)
		}
	}
	return out
}

func save(dir, profile string, c *Catalog) error {
	p := path(dir, profile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "catalog-*.tmp")
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), p)
}

// Load asks the instance with If-None-Match on every call and only downloads
// what changed. force drops the ETag and refetches the tools. When the
// instance cannot be reached, the cache is returned with the error as warning.
func Load(ctx context.Context, cl *api.Client, dir, profile string, force bool) (c *Catalog, warning error, err error) {
	cached := Cached(dir, profile)
	etag := ""
	if cached != nil && !force {
		etag = cached.ETag
	}

	body, newETag, notModified, err := cl.Manifest(ctx, etag)
	dirty := true
	switch {
	case errors.Is(err, api.ErrNoManifest):
		c = &Catalog{Manifest: Manifest{MCPServers: DefaultServers}}
		if cached != nil && !cached.HasManifest {
			c.Tools, c.ToolsAt = cached.Tools, cached.ToolsAt
		}
	case err != nil:
		if cached != nil {
			return cached, fmt.Errorf("%s: using cached commands: %w", profile, err), nil
		}
		return nil, nil, fmt.Errorf("%s: %w", profile, err)
	case notModified && cached != nil:
		c, dirty = cached, false
	case notModified:
		return nil, nil, fmt.Errorf("%s: 304 without a cached manifest", profile)
	default:
		c = &Catalog{ETag: newETag, HasManifest: true}
		if err := json.Unmarshal(body, &c.Manifest); err != nil {
			return nil, nil, fmt.Errorf("%s: invalid manifest: %w", profile, err)
		}
		c.Manifest.MCPServers = validServers(c.Manifest.MCPServers)
		if cached != nil && cached.Manifest.Hash == c.Manifest.Hash && cached.Manifest.Hash != "" {
			c.Tools, c.ToolsAt = cached.Tools, cached.ToolsAt
		}
	}

	if force || c.Tools == nil || time.Since(c.ToolsAt) > ToolsTTL {
		old := c.Tools
		tools, failed := fetchTools(ctx, cl, c.Manifest.MCPServers)
		for _, name := range failed {
			// Keep what we knew and try again on the next call.
			if t, ok := old[name]; ok {
				tools[name] = t
			}
		}
		c.Tools = tools
		if len(failed) == 0 {
			c.ToolsAt = time.Now()
		}
		dirty = true
	}
	if dirty {
		if err := save(dir, profile, c); err != nil {
			return c, fmt.Errorf("%s: cache not written: %w", profile, err), nil
		}
	}
	return c, nil, nil
}

// fetchTools lists the tools of every server in parallel. A server that
// refuses (MCP switched off, no permission) simply offers nothing; any other
// error is reported in failed, so the caller does not cache an empty list.
func fetchTools(ctx context.Context, cl *api.Client, servers []Server) (out map[string][]api.Tool, failed []string) {
	out = map[string][]api.Tool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range servers {
		wg.Add(1)
		go func(s Server) {
			defer wg.Done()
			tools, err := cl.ListTools(ctx, s.Path)
			if err != nil {
				var se *api.StatusError
				if !errors.As(err, &se) || (se.Status != 401 && se.Status != 403 && se.Status != 404) {
					mu.Lock()
					failed = append(failed, s.Name)
					mu.Unlock()
				}
				return
			}
			mu.Lock()
			out[s.Name] = tools
			mu.Unlock()
		}(s)
	}
	wg.Wait()
	return out, failed
}
