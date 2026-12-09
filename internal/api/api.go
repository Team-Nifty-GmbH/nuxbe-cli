// Package api talks to one Flux instance: the CLI manifest, action execution
// and the MCP endpoints (JSON-RPC over HTTP).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

var (
	actionName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	mcpPath    = regexp.MustCompile(`^/[A-Za-z0-9/_.-]*$`)
)

// ValidActionName: action names go into the URL path, nothing else may.
func ValidActionName(s string) bool { return actionName.MatchString(s) && s != "." && s != ".." }

// ValidPath accepts only plain absolute paths on the instance itself, so a
// manifest cannot point requests (and the token) at another host.
func ValidPath(s string) bool {
	return mcpPath.MatchString(s) && !strings.Contains(s, "//") && !strings.Contains(s, "..")
}

// ErrNoManifest means the instance does not have nuxbe-cli-manifest installed.
var ErrNoManifest = errors.New("instance has no /api/cli/manifest (package team-nifty-gmbh/nuxbe-cli-manifest missing)")

type Client struct {
	BaseURL   string
	Token     string
	UserAgent string
	HTTP      *http.Client

	id atomic.Int64
}

func New(baseURL, token, version string) *Client {
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		Token:     token,
		UserAgent: "nuxbe-cli/" + version,
		HTTP: &http.Client{Timeout: 120 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme || len(via) >= 10 {
				return http.ErrUseLastResponse
			}
			return nil
		}},
	}
}

// StatusError carries a non success HTTP answer.
type StatusError struct {
	Status int
	Body   []byte
}

func (e *StatusError) Error() string {
	msg := strings.TrimSpace(string(e.Body))
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(e.Body, &m) == nil && m.Message != "" {
		msg = m.Message
	}
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	switch e.Status {
	case http.StatusUnauthorized:
		return "401 unauthorized: token invalid or expired, run nuxbe login again"
	case http.StatusForbidden:
		return "403 forbidden: " + msg
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, msg)
}

func (c *Client) do(ctx context.Context, method, path string, body any, header http.Header) (*http.Response, []byte, error) {
	if !ValidPath(path) {
		return nil, nil, fmt.Errorf("refusing path %q", path)
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, r)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	return resp, b, err
}

// Manifest fetches /api/cli/manifest. With a matching etag the server answers
// 304 and notModified is true.
func (c *Client) Manifest(ctx context.Context, etag string) (body []byte, newETag string, notModified bool, err error) {
	h := http.Header{}
	if etag != "" {
		h.Set("If-None-Match", etag)
	}
	resp, b, err := c.do(ctx, http.MethodGet, "/api/cli/manifest", nil, h)
	if err != nil {
		return nil, "", false, err
	}
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return nil, etag, true, nil
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", false, ErrNoManifest
	case resp.StatusCode != http.StatusOK:
		return nil, "", false, &StatusError{resp.StatusCode, b}
	}
	return b, resp.Header.Get("ETag"), false, nil
}

// Action runs (or with validateOnly only validates) a Flux action.
func (c *Client) Action(ctx context.Context, name string, data map[string]any, validateOnly bool) (json.RawMessage, error) {
	if !ValidActionName(name) {
		return nil, fmt.Errorf("invalid action name %q", name)
	}
	path := "/api/cli/actions/" + url.PathEscape(name)
	if validateOnly {
		path += "/validate"
	}
	if data == nil {
		data = map[string]any{}
	}
	resp, b, err := c.do(ctx, http.MethodPost, path, data, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return b, &StatusError{resp.StatusCode, b}
	}
	return b, nil
}

// Tool is one MCP tool as tools/list returns it.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	Annotations struct {
		ReadOnlyHint bool `json:"readOnlyHint,omitempty"`
	} `json:"annotations"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c *Client) rpc(ctx context.Context, path, method string, params any, out any) error {
	req := map[string]any{"jsonrpc": "2.0", "id": c.id.Add(1), "method": method}
	if params != nil {
		req["params"] = params
	}
	h := http.Header{}
	h.Set("Accept", "application/json, text/event-stream")
	resp, b, err := c.do(ctx, http.MethodPost, path, req, h)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &StatusError{resp.StatusCode, b}
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		b = lastSSEData(b)
	}
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("%s %s: invalid answer: %w", path, method, err)
	}
	if env.Error != nil {
		return fmt.Errorf("%s: %s", method, env.Error.Message)
	}
	return json.Unmarshal(env.Result, out)
}

func lastSSEData(b []byte) []byte {
	var last []byte
	for _, line := range bytes.Split(b, []byte("\n")) {
		if d, ok := bytes.CutPrefix(bytes.TrimRight(line, "\r"), []byte("data:")); ok {
			last = bytes.TrimSpace(d)
		}
	}
	return last
}

func (c *Client) ListTools(ctx context.Context, path string) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for page := 0; page < 100; page++ {
		var params any
		if cursor != "" {
			params = map[string]string{"cursor": cursor}
		}
		// A fresh value per page: decoding into the previous one would reuse
		// the RawMessage buffers that all still points at.
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := c.rpc(ctx, path, "tools/list", params, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		if res.NextCursor == "" || res.NextCursor == cursor {
			return all, nil
		}
		cursor = res.NextCursor
	}
	return all, nil
}

// CallTool runs an MCP tool. A text result that holds JSON comes back as that
// JSON, other text as a JSON string.
func (c *Client) CallTool(ctx context.Context, path, name string, args map[string]any) (json.RawMessage, error) {
	if args == nil {
		args = map[string]any{}
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := c.rpc(ctx, path, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
		return nil, err
	}
	var texts []string
	for _, p := range res.Content {
		if p.Type == "text" {
			texts = append(texts, p.Text)
		}
	}
	text := strings.Join(texts, "\n")
	if res.IsError {
		return nil, errors.New(strings.TrimSpace(text))
	}
	if len(res.StructuredContent) > 0 {
		return res.StructuredContent, nil
	}
	if json.Valid([]byte(text)) {
		return json.RawMessage(text), nil
	}
	b, _ := json.Marshal(text)
	return b, nil
}
