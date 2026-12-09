// Package cli builds the nuxbe command tree: fixed commands plus the ones
// each instance offers through its manifest and MCP tools.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/api"
	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/catalog"
	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/config"
)

// App carries what every command needs; tests swap the writers.
type App struct {
	Version string
	Out     io.Writer
	Err     io.Writer
	In      io.Reader
	// OpenBrowser opens the login page; tests replace it.
	OpenBrowser func(url string) error

	cfg      *config.Config
	cacheDir string
	jsonOut  bool
	instance string
	all      bool
	yes      bool
	refresh  bool

	catalogs map[string]*catalog.Catalog
}

// builtins never need a catalog of an instance.
var builtins = map[string]bool{
	"profiles": true, "login": true, "logout": true, "query": true, "refresh": true,
	"help": true, "completion": true, "__complete": true, "__completeNoDesc": true,
}

// reserved names a server group must not take.
var reserved = map[string]bool{"action": true, "actions": true}

func init() {
	for k := range builtins {
		reserved[k] = true
	}
}

func Run(ctx context.Context, app *App, args []string) error {
	if app.Out == nil {
		app.Out = os.Stdout
	}
	if app.Err == nil {
		app.Err = os.Stderr
	}
	if app.In == nil {
		app.In = os.Stdin
	}
	if app.OpenBrowser == nil {
		app.OpenBrowser = openBrowser
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	app.cfg = cfg
	if app.cacheDir, err = config.CacheDir(); err != nil {
		return err
	}

	pre := prescan(args)
	if pre.first == "" || pre.first == "help" || strings.HasPrefix(pre.first, "__complete") {
		// Help and shell completion use the cached instance commands without
		// asking the instance.
		app.catalogs = map[string]*catalog.Catalog{}
		if profiles, err := cfg.Resolve(pre.instance, pre.all); err == nil {
			for _, p := range profiles {
				if c := catalog.Cached(app.cacheDir, p); c != nil {
					app.catalogs[p] = c
				}
			}
		}
	} else if !builtins[pre.first] {
		profiles, err := app.resolve(pre.instance, pre.all)
		if err != nil {
			return err
		}
		if err := app.loadCatalogs(ctx, profiles, pre.refresh); err != nil {
			return err
		}
		// An unknown command may be new on the instance: reload once.
		if !pre.refresh && !app.knows(pre.first, pre.second) {
			if err := app.loadCatalogs(ctx, profiles, true); err != nil {
				return err
			}
		}
	}

	root := app.root()
	root.SetArgs(args)
	root.SetOut(app.Out)
	root.SetErr(app.Err)
	root.SetIn(app.In)
	return root.ExecuteContext(ctx)
}

// resolve picks the profiles and refuses to send one NUXBE_TOKEN to several
// instances.
func (app *App) resolve(instance string, all bool) ([]string, error) {
	profiles, err := app.cfg.Resolve(instance, all)
	if err == nil && len(profiles) > 1 && os.Getenv("NUXBE_TOKEN") != "" {
		return nil, errors.New("NUXBE_TOKEN works with one instance only, not with --all or several -i profiles")
	}
	return profiles, err
}

type prescanned struct {
	first, second, instance string
	all, refresh            bool
}

// prescan finds the command and the instance flags before cobra parses, since
// the command tree depends on them.
func prescan(args []string) prescanned {
	var p prescanned
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			i = len(args)
		case a == "--all" || a == "--all=true":
			p.all = true
		case a == "--refresh":
			p.refresh = true
		case a == "-i" || a == "--instance":
			if i+1 < len(args) {
				p.instance = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--instance="):
			p.instance = strings.TrimPrefix(a, "--instance=")
		case strings.HasPrefix(a, "-i="):
			p.instance = strings.TrimPrefix(a, "-i=")
		case strings.HasPrefix(a, "-i") && !strings.HasPrefix(a, "--"):
			p.instance = strings.TrimPrefix(a, "-i")
		case strings.HasPrefix(a, "-"):
			// a flag of the command; its value (if any) may follow and is
			// taken for a positional below, which only matters for the first two.
		default:
			if p.first == "" {
				p.first = a
			} else if p.second == "" {
				p.second = a
			}
		}
	}
	return p
}

func (app *App) loadCatalogs(ctx context.Context, profiles []string, force bool) error {
	type res struct {
		c       *catalog.Catalog
		warning error
		err     error
	}
	results := make([]res, len(profiles))
	var wg sync.WaitGroup
	for i, p := range profiles {
		wg.Add(1)
		go func(i int, p string) {
			defer wg.Done()
			cl, err := app.client(p)
			if err != nil {
				results[i].err = err
				return
			}
			results[i].c, results[i].warning, results[i].err = catalog.Load(ctx, cl, app.cacheDir, p, force)
		}(i, p)
	}
	wg.Wait()
	app.catalogs = map[string]*catalog.Catalog{}
	var errs []error
	for i, r := range results {
		if r.warning != nil {
			fmt.Fprintln(app.Err, "warning:", r.warning)
		}
		if r.err != nil {
			errs = append(errs, r.err)
			continue
		}
		app.catalogs[profiles[i]] = r.c
	}
	if len(app.catalogs) == 0 {
		return errors.Join(errs...)
	}
	for _, e := range errs {
		fmt.Fprintln(app.Err, "warning:", e)
	}
	return nil
}

func (app *App) client(profile string) (*api.Client, error) {
	p, ok := app.cfg.Profiles[profile]
	if !ok {
		return nil, fmt.Errorf("unknown profile %q", profile)
	}
	token, err := config.Token(profile)
	if err != nil {
		return nil, err
	}
	return api.New(p.URL, token, app.Version), nil
}

// knows reports whether the cached catalogs offer the command.
func (app *App) knows(first, second string) bool {
	if first == "actions" {
		return true
	}
	for _, c := range app.catalogs {
		if first == "action" {
			// Unlisted actions still run through the generic fallback.
			return true
		}
		for _, s := range c.Manifest.MCPServers {
			if groupName(s.Name) != first {
				continue
			}
			if second == "" || second == "help" {
				return true
			}
			for _, t := range c.Tools[s.Name] {
				if t.Name == second {
					return true
				}
			}
		}
	}
	return false
}

func (app *App) root() *cobra.Command {
	root := &cobra.Command{
		Use:           "nuxbe",
		Short:         "Command line for nuxbe / Flux ERP instances",
		Long:          "Command line for nuxbe / Flux ERP instances.\n\nBesides the fixed commands, every instance brings its own: one group per MCP endpoint\n(tools) and its actions (nuxbe action <name>). They are read from the instance and cached.",
		Version:       app.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	pf := root.PersistentFlags()
	pf.BoolVar(&app.jsonOut, "json", false, "print JSON instead of a table")
	pf.StringVarP(&app.instance, "instance", "i", "", "profile(s) to use, comma separated (default: the default profile)")
	pf.BoolVar(&app.all, "all", false, "run against all profiles in parallel")
	pf.BoolVarP(&app.yes, "yes", "y", false, "run a writing command (without: preview only)")
	pf.BoolVar(&app.refresh, "refresh", false, "reload the commands of the instance before running")

	root.AddCommand(app.profilesCmd(), app.loginCmd(), app.logoutCmd(), app.queryCmd(), app.refreshCmd(),
		app.actionsCmd(), app.actionCmd())
	for _, g := range app.groups() {
		root.AddCommand(g)
	}
	return root
}

// result is one instance's answer.
type result struct {
	profile string
	raw     json.RawMessage
	err     error
}

// fanOut runs fn for every selected profile in parallel and prints the
// answers. A single instance prints plain; several print per instance.
func (app *App) fanOut(ctx context.Context, fn func(ctx context.Context, profile string, cl *api.Client) (json.RawMessage, error)) error {
	profiles, err := app.resolve(app.instance, app.all)
	if err != nil {
		return err
	}
	results := make([]result, len(profiles))
	var wg sync.WaitGroup
	for i, p := range profiles {
		wg.Add(1)
		go func(i int, p string) {
			defer wg.Done()
			results[i].profile = p
			cl, err := app.client(p)
			if err != nil {
				results[i].err = err
				return
			}
			results[i].raw, results[i].err = fn(ctx, p, cl)
		}(i, p)
	}
	wg.Wait()
	return app.print(results)
}

func (app *App) print(results []result) error {
	failed := 0
	if len(results) == 1 {
		r := results[0]
		if r.err != nil {
			return r.err
		}
		if app.jsonOut {
			return printJSON(app.Out, r.raw)
		}
		return printTable(app.Out, r.raw)
	}
	if app.jsonOut {
		out := map[string]any{}
		for _, r := range results {
			if r.err != nil {
				failed++
				out[r.profile] = map[string]string{"error": r.err.Error()}
			} else {
				out[r.profile] = r.raw
			}
		}
		if err := printJSON(app.Out, out); err != nil {
			return err
		}
	} else {
		sort.SliceStable(results, func(i, j int) bool { return results[i].profile < results[j].profile })
		for i, r := range results {
			if i > 0 {
				fmt.Fprintln(app.Out)
			}
			fmt.Fprintf(app.Out, "== %s ==\n", r.profile)
			if r.err != nil {
				failed++
				fmt.Fprintln(app.Out, "error:", r.err)
				continue
			}
			if err := printTable(app.Out, r.raw); err != nil {
				return err
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d instances failed", failed, len(results))
	}
	return nil
}
