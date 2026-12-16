package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/api"
	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/catalog"
)

// groupName maps an MCP endpoint to its command: the root endpoint is "core".
func groupName(server string) string {
	if server == "nuxbe" {
		server = "core"
	}
	if reserved[server] {
		return "mcp-" + server
	}
	return server
}

// schema is the subset of JSON Schema the flags are built from.
type schema struct {
	Type        any                `json:"type"`
	Description string             `json:"description"`
	Properties  map[string]*schema `json:"properties"`
	Required    []string           `json:"required"`
	Enum        []any              `json:"enum"`
	Items       *schema            `json:"items"`
	Model       string             `json:"x-model"`
}

// kind is the first non null type.
func (s *schema) kind() string {
	switch t := s.Type.(type) {
	case string:
		return t
	case []any:
		for _, v := range t {
			if v, ok := v.(string); ok && v != "null" {
				return v
			}
		}
	}
	return ""
}

func parseSchema(raw json.RawMessage) *schema {
	s := &schema{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, s)
	}
	return s
}

// groups builds one command group per MCP endpoint over all loaded catalogs.
func (app *App) groups() []*cobra.Command {
	type toolEntry struct {
		server string
		tool   api.Tool
	}
	byGroup := map[string]map[string]toolEntry{}
	for _, c := range app.catalogs {
		for _, s := range c.Manifest.MCPServers {
			g := groupName(s.Name)
			if byGroup[g] == nil {
				byGroup[g] = map[string]toolEntry{}
			}
			for _, t := range c.Tools[s.Name] {
				// The command writes if any selected instance says so.
				if old, ok := byGroup[g][t.Name]; !ok || (old.tool.Annotations.ReadOnlyHint && !t.Annotations.ReadOnlyHint) {
					byGroup[g][t.Name] = toolEntry{s.Name, t}
				}
			}
		}
	}
	names := make([]string, 0, len(byGroup))
	for g := range byGroup {
		names = append(names, g)
	}
	sort.Strings(names)

	var out []*cobra.Command
	for _, g := range names {
		if len(byGroup[g]) == 0 {
			continue
		}
		group := &cobra.Command{
			Use:   g,
			Short: "Tools of the " + g + " endpoint",
			Args:  cobra.NoArgs,
			RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
		}
		for _, e := range byGroup[g] {
			group.AddCommand(app.toolCmd(e.server, e.tool))
		}
		out = append(out, group)
	}
	return out
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func (app *App) toolCmd(server string, t api.Tool) *cobra.Command {
	sc := parseSchema(t.InputSchema)
	short := firstLine(t.Description)
	if short == "" {
		short = t.Title
	}
	write := !t.Annotations.ReadOnlyHint
	if write {
		short += " [writes, needs --yes]"
	}
	cmd := &cobra.Command{
		Use:   t.Name,
		Short: short,
		Long:  strings.TrimSpace(t.Description),
		Args:  cobra.NoArgs,
	}
	fl := addSchemaFlags(cmd, sc)
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		args, err := fl.values(cmd)
		if err != nil {
			return err
		}
		if !app.yes && (write || !app.readOnlyEverywhere(server, t.Name)) {
			return app.previewTool(server, t.Name, args)
		}
		return app.fanOut(cmd.Context(), func(ctx context.Context, p string, cl *api.Client) (json.RawMessage, error) {
			s := app.serverPath(p, server)
			if s == "" {
				return nil, fmt.Errorf("%s has no %s endpoint", p, groupName(server))
			}
			return cl.CallTool(ctx, s, t.Name, args)
		})
	}
	return cmd
}

// readOnlyEverywhere: a tool runs without --yes only if every selected
// instance's own catalog lists it as read only.
func (app *App) readOnlyEverywhere(server, tool string) bool {
	profiles, err := app.resolve(app.instance, app.all)
	if err != nil {
		return false
	}
	for _, p := range profiles {
		c := app.catalogs[p]
		if c == nil {
			return false
		}
		found := false
		for _, t := range c.Tools[server] {
			if t.Name == tool {
				if !t.Annotations.ReadOnlyHint {
					return false
				}
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (app *App) serverPath(profile, server string) string {
	c := app.catalogs[profile]
	if c == nil {
		return ""
	}
	if s := c.Server(server); s != nil {
		return s.Path
	}
	return ""
}

func (app *App) previewTool(server, tool string, args map[string]any) error {
	profiles, err := app.resolve(app.instance, app.all)
	if err != nil {
		return err
	}
	if app.jsonOut {
		return printJSON(app.Out, map[string]any{"preview": true, "tool": groupName(server) + " " + tool, "instances": profiles, "arguments": args})
	}
	b, _ := json.MarshalIndent(args, "", "  ")
	fmt.Fprintf(app.Out, "Preview, nothing was sent.\n\nTool:      %s %s\nInstances: %s\nArguments: %s\n\nRun again with --yes to execute.\n",
		groupName(server), tool, strings.Join(profiles, ", "), b)
	return nil
}

func (app *App) actionCmd() *cobra.Command {
	var data string
	cmd := &cobra.Command{
		Use:   "action <name>",
		Short: "Run a nuxbe action (preview unless --yes)",
		Long: "Run a nuxbe action of the instance. Every action of its manifest is a subcommand with\n" +
			"flags from its rules; any action also works generically with --data.\n" +
			"Without --yes the instance only validates the data and nothing is changed.",
		Example: `  nuxbe action contact.update --id 42 --customer-number C-100
  nuxbe action contact.update --data '{"id": 42, "customer_number": "C-100"}' --yes`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			payload, err := parseData(data)
			if err != nil {
				return err
			}
			return app.runAction(cmd.Context(), args[0], payload)
		},
	}
	cmd.Flags().StringVar(&data, "data", "", "action data as JSON object")

	seen := map[string]bool{}
	var names []string
	actions := map[string]catalog.Action{}
	for _, c := range app.catalogs {
		for _, a := range c.Manifest.Actions {
			if !seen[a.Name] {
				seen[a.Name] = true
				names = append(names, a.Name)
				actions[a.Name] = a
			}
		}
	}
	sort.Strings(names)
	for _, n := range names {
		cmd.AddCommand(app.actionSubCmd(actions[n]))
	}
	return cmd
}

func (app *App) actionSubCmd(a catalog.Action) *cobra.Command {
	sc := parseSchema(a.Schema)
	short := a.Description
	if len(a.Models) > 0 {
		short += " (" + strings.Join(a.Models, ", ") + ")"
	}
	cmd := &cobra.Command{Use: a.Name, Short: short, Args: cobra.NoArgs}
	fl := addSchemaFlags(cmd, sc)
	fl.required = nil // the action fills some itself, the server validates
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		data, err := fl.values(cmd)
		if err != nil {
			return err
		}
		return app.runAction(cmd.Context(), a.Name, data)
	}
	return cmd
}

// runAction validates on the instance without --yes and executes with it.
func (app *App) runAction(ctx context.Context, name string, data map[string]any) error {
	if !app.yes && !app.jsonOut {
		b, _ := json.MarshalIndent(data, "", "  ")
		fmt.Fprintf(app.Out, "Preview of %s, validated by the instance, nothing changed.\nData: %s\n\n", name, b)
	}
	err := app.fanOut(ctx, func(ctx context.Context, p string, cl *api.Client) (json.RawMessage, error) {
		raw, err := cl.Action(ctx, name, data, !app.yes)
		if err == nil && !app.yes && app.jsonOut {
			raw, _ = json.Marshal(map[string]any{"preview": true, "result": raw})
		}
		var se *api.StatusError
		if errors.As(err, &se) && se.Status == 422 {
			return nil, fmt.Errorf("validation failed: %s", strings.TrimSpace(string(se.Body)))
		}
		return raw, err
	})
	if err == nil && !app.yes && !app.jsonOut {
		fmt.Fprintln(app.Out, "\nRun again with --yes to execute.")
	}
	return err
}

func parseData(s string) (map[string]any, error) {
	if s == "" {
		return map[string]any{}, nil
	}
	m := map[string]any{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("--data must be a JSON object: %w", err)
	}
	return m, nil
}

// flagSet maps flag names back to schema properties.
type flagSet struct {
	props    map[string]*schema
	flags    map[string]string // flag name -> property
	required []string
	data     *string
}

// reservedFlags are global flags a property must not shadow.
var reservedFlags = map[string]bool{"json": true, "instance": true, "all": true, "yes": true, "refresh": true, "help": true, "data": true, "version": true}

func addSchemaFlags(cmd *cobra.Command, sc *schema) *flagSet {
	fs := &flagSet{props: sc.Properties, flags: map[string]string{}, required: sc.Required, data: new(string)}
	cmd.Flags().StringVar(fs.data, "data", "", "arguments as JSON object (flags override its keys)")
	names := make([]string, 0, len(sc.Properties))
	for n := range sc.Properties {
		names = append(names, n)
	}
	sort.Strings(names)
	req := map[string]bool{}
	for _, r := range sc.Required {
		req[r] = true
	}
	for _, prop := range names {
		p := sc.Properties[prop]
		if p == nil {
			p = &schema{}
			sc.Properties[prop] = p
		}
		flag := strings.ReplaceAll(prop, "_", "-")
		if reservedFlags[flag] || cmd.Flags().Lookup(flag) != nil {
			flag = "arg-" + flag
		}
		fs.flags[flag] = prop
		usage := firstLine(p.Description)
		if t := p.kind(); t != "" {
			usage = strings.TrimSpace("(" + t + ") " + usage)
		}
		if p.Model != "" {
			usage += " [id of " + p.Model + "]"
		}
		if len(p.Enum) > 0 {
			usage += fmt.Sprintf(" one of %v", p.Enum)
		}
		if req[prop] {
			usage += " (required)"
		}
		if p.kind() == "boolean" {
			cmd.Flags().Bool(flag, false, usage)
		} else {
			cmd.Flags().String(flag, "", usage)
		}
	}
	return fs
}

// values collects --data and the set flags, converted to their schema types.
func (fs *flagSet) values(cmd *cobra.Command) (map[string]any, error) {
	out, err := parseData(*fs.data)
	if err != nil {
		return nil, err
	}
	var convErr error
	cmd.Flags().Visit(func(f *pflag.Flag) {
		prop, ok := fs.flags[f.Name]
		if !ok || convErr != nil {
			return
		}
		v, err := convert(fs.props[prop], f.Value.String())
		if err != nil {
			convErr = fmt.Errorf("--%s: %w", f.Name, err)
			return
		}
		out[prop] = v
	})
	if convErr != nil {
		return nil, convErr
	}
	var missing []string
	for _, r := range fs.required {
		if _, ok := out[r]; !ok {
			missing = append(missing, "--"+flagFor(fs, r))
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

func flagFor(fs *flagSet, prop string) string {
	for f, p := range fs.flags {
		if p == prop {
			return f
		}
	}
	return prop
}

// convert turns a flag string into the type the schema asks for. "null"
// clears a nullable field.
func convert(s *schema, v string) (any, error) {
	if v == "null" {
		return nil, nil
	}
	switch s.kind() {
	case "integer":
		return strconv.ParseInt(v, 10, 64)
	case "number":
		return strconv.ParseFloat(v, 64)
	case "boolean":
		return strconv.ParseBool(v)
	case "array":
		if strings.HasPrefix(strings.TrimSpace(v), "[") {
			var a []any
			err := json.Unmarshal([]byte(v), &a)
			return a, err
		}
		var a []any
		for _, part := range strings.Split(v, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			item := &schema{}
			if s.Items != nil {
				item = s.Items
			}
			c, err := convert(item, part)
			if err != nil {
				return nil, err
			}
			a = append(a, c)
		}
		return a, nil
	case "object":
		var m map[string]any
		err := json.Unmarshal([]byte(v), &m)
		return m, err
	}
	return v, nil
}
