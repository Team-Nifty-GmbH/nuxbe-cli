package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/api"
	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/catalog"
	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/config"
)

func (app *App) profilesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profiles",
		Short: "List the instance profiles",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			type row struct {
				Name     string `json:"name"`
				URL      string `json:"url"`
				Default  bool   `json:"default"`
				LoggedIn bool   `json:"logged_in"`
			}
			var list []row
			for _, n := range app.cfg.Names() {
				_, err := config.Token(n)
				list = append(list, row{n, app.cfg.Profiles[n].URL, n == app.cfg.Default, err == nil})
			}
			if app.jsonOut {
				if list == nil {
					list = []row{}
				}
				return printJSON(app.Out, list)
			}
			if len(list) == 0 {
				fmt.Fprintln(app.Out, "no profiles yet, run: nuxbe login <profile> --url https://your-instance")
				return nil
			}
			tw := tabwriter.NewWriter(app.Out, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tURL\tDEFAULT\tLOGGED IN")
			for _, r := range list {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Name, r.URL, mark(r.Default), mark(r.LoggedIn))
			}
			return tw.Flush()
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "default <profile>",
		Short: "Make a profile the default",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, ok := app.cfg.Profiles[args[0]]; !ok {
				return fmt.Errorf("unknown profile %q", args[0])
			}
			app.cfg.Default = args[0]
			return app.cfg.Save()
		},
	}, &cobra.Command{
		Use:   "remove <profile>",
		Short: "Remove a profile and its token",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, ok := app.cfg.Profiles[args[0]]; !ok {
				return fmt.Errorf("unknown profile %q", args[0])
			}
			app.cfg.Remove(args[0])
			if err := config.DeleteToken(args[0]); err != nil {
				return err
			}
			return app.cfg.Save()
		},
	})
	return cmd
}

func mark(b bool) string {
	if b {
		return "yes"
	}
	return ""
}

func (app *App) logoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout <profile>",
		Short: "Delete the token of a profile from the keychain",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return config.DeleteToken(args[0])
		},
	}
}

func (app *App) refreshCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "refresh",
		Short: "Reload the commands of the instance(s)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			profiles, err := app.cfg.Resolve(app.instance, app.all)
			if err != nil {
				return err
			}
			if err := app.loadCatalogs(cmd.Context(), profiles, true); err != nil {
				return err
			}
			for _, p := range profiles {
				c := app.catalogs[p]
				if c == nil {
					continue
				}
				tools := 0
				for _, t := range c.Tools {
					tools += len(t)
				}
				note := ""
				if !c.HasManifest {
					note = " (no manifest package on the instance)"
				}
				fmt.Fprintf(app.Out, "%s: %d actions, %d MCP endpoints, %d tools%s\n", p, len(c.Manifest.Actions), len(c.Manifest.MCPServers), tools, note)
			}
			return nil
		},
	}
}

func (app *App) queryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "query <sql>",
		Short: "Run a read only SQL query (SELECT, SHOW, EXPLAIN, DESCRIBE)",
		Example: `  nuxbe query "SELECT id, name FROM order_types WHERE is_active = 1"
  nuxbe query --all "SELECT COUNT(*) AS open FROM tickets WHERE state = 'open'"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return app.fanOut(cmd.Context(), func(ctx context.Context, _ string, cl *api.Client) (json.RawMessage, error) {
				return cl.CallTool(ctx, catalog.DefaultServers[0].Path, "database-query", map[string]any{"query": args[0]})
			})
		},
	}
}

func (app *App) actionsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "actions [filter]",
		Short: "List the actions the instance offers you",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			filter := ""
			if len(args) == 1 {
				filter = strings.ToLower(args[0])
			}
			return app.fanOut(cmd.Context(), func(_ context.Context, p string, _ *api.Client) (json.RawMessage, error) {
				c := app.catalogs[p]
				if c == nil {
					return nil, fmt.Errorf("no catalog for %s", p)
				}
				if !c.HasManifest {
					return nil, api.ErrNoManifest
				}
				type row struct {
					Name        string `json:"name"`
					Models      string `json:"models"`
					Description string `json:"description"`
				}
				list := []row{}
				for _, a := range c.Manifest.Actions {
					if filter == "" || strings.Contains(strings.ToLower(a.Name), filter) {
						list = append(list, row{a.Name, strings.Join(a.Models, ","), a.Description})
					}
				}
				return json.Marshal(list)
			})
		},
	}
}
