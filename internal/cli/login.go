package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Team-Nifty-GmbH/nuxbe-cli/internal/config"
)

func (app *App) loginCmd() *cobra.Command {
	var rawURL string
	var tokenStdin, setDefault bool
	cmd := &cobra.Command{
		Use:   "login <profile>",
		Short: "Log in to an instance (browser, or a personal token with --token)",
		Long: "Logs in through the browser (OAuth with PKCE) and stores the token in the system keychain.\n" +
			"With --token the token is read from stdin instead, e.g. a personal API token of the user.",
		Example: `  nuxbe login acme --url https://erp.example.com
  echo "$TOKEN" | nuxbe login acme --url https://erp.example.com --token`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if rawURL != "" {
				if err := app.cfg.Set(name, rawURL); err != nil {
					return err
				}
			}
			p, ok := app.cfg.Profiles[name]
			if !ok {
				return fmt.Errorf("unknown profile %q, pass --url https://<host>", name)
			}
			if setDefault {
				app.cfg.Default = name
			}

			var token string
			var err error
			if tokenStdin {
				token, err = readToken(app)
			} else {
				token, err = app.browserLogin(cmd.Context(), p.URL)
			}
			if err != nil {
				return err
			}
			if err := checkToken(cmd.Context(), p.URL, token); err != nil {
				return err
			}
			if err := config.SetToken(name, token); err != nil {
				return fmt.Errorf("keychain: %w", err)
			}
			if err := app.cfg.Save(); err != nil {
				return err
			}
			fmt.Fprintf(app.Out, "Logged in to %s (%s).\n", name, p.URL)
			return nil
		},
	}
	cmd.Flags().StringVar(&rawURL, "url", "", "instance URL, creates or changes the profile")
	cmd.Flags().BoolVar(&tokenStdin, "token", false, "read a token from stdin instead of the browser login")
	cmd.Flags().BoolVar(&setDefault, "default", false, "make this the default profile")
	return cmd
}

func readToken(app *App) (string, error) {
	fmt.Fprint(app.Err, "Token: ")
	line, err := bufio.NewReader(app.In).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "Bearer ")
	if t == "" {
		return "", errors.New("empty token")
	}
	return t, nil
}

var httpClient = &http.Client{Timeout: 30 * time.Second}

// checkToken asks the instance whether the token works. The CLI manifest needs
// no route permission; instances without it fall back to the core endpoint.
func checkToken(ctx context.Context, base, token string) error {
	base = strings.TrimRight(base, "/")
	status, err := tokenStatus(ctx, base+"/api/cli/manifest", token)
	if err == nil && status == http.StatusNotFound {
		status, err = tokenStatus(ctx, base+"/api/auth/token/validate", token)
	}
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("token rejected by the instance (HTTP %d)", status)
	}
	return nil
}

func tokenStatus(ctx context.Context, u, token string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// browserLogin runs the OAuth authorization code flow with PKCE against the
// instance, with a one time callback on 127.0.0.1.
func (app *App) browserLogin(ctx context.Context, base string) (string, error) {
	base = strings.TrimRight(base, "/")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = ln.Close() }()
	redirect := fmt.Sprintf("http://%s/callback", ln.Addr())

	clientID, err := registerClient(ctx, base, redirect)
	if err != nil {
		return "", fmt.Errorf("browser login not available (%w), use --token", err)
	}

	verifier := randomString(48)
	sum := sha256.Sum256([]byte(verifier))
	state := randomString(16)
	q := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirect},
		"response_type":         {"code"},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {state},
	}
	authURL := base + "/oauth/authorize?" + q.Encode()

	type cb struct {
		code string
		err  error
	}
	done := make(chan cb, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		res := cb{code: q.Get("code")}
		switch {
		case q.Get("error") != "":
			res.err = fmt.Errorf("%s: %s", q.Get("error"), q.Get("error_description"))
		case q.Get("state") != state:
			res.err = errors.New("state mismatch")
		case res.code == "":
			res.err = errors.New("no code in callback")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if res.err != nil {
			fmt.Fprint(w, "<p>Login failed. You can close this window.</p>")
		} else {
			fmt.Fprint(w, "<p>Logged in to the nuxbe CLI. You can close this window.</p>")
		}
		select {
		case done <- res:
		default:
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	fmt.Fprintf(app.Err, "Opening the browser to log in. If it does not open, visit:\n%s\n", authURL)
	if err := app.OpenBrowser(authURL); err != nil {
		fmt.Fprintln(app.Err, "could not open the browser:", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var res cb
	select {
	case res = <-done:
	case <-ctx.Done():
		return "", errors.New("login timed out")
	}
	if res.err != nil {
		return "", res.err
	}
	return exchangeCode(ctx, base, clientID, redirect, res.code, verifier)
}

func postJSON(ctx context.Context, u string, body any, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s: HTTP %d %s", u, resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	return json.Unmarshal(rb, out)
}

func registerClient(ctx context.Context, base, redirect string) (string, error) {
	var res struct {
		ClientID string `json:"client_id"`
	}
	err := postJSON(ctx, base+"/oauth/register", map[string]any{
		"redirect_uris": []string{redirect},
		"client_name":   "nuxbe CLI",
	}, &res)
	if err == nil && res.ClientID == "" {
		err = errors.New("no client_id")
	}
	return res.ClientID, err
}

func exchangeCode(ctx context.Context, base, clientID, redirect, code, verifier string) (string, error) {
	var res struct {
		AccessToken string `json:"access_token"`
	}
	err := postJSON(ctx, base+"/oauth/token", map[string]string{
		"grant_type":    "authorization_code",
		"code":          code,
		"redirect_uri":  redirect,
		"client_id":     clientID,
		"code_verifier": verifier,
	}, &res)
	if err == nil && res.AccessToken == "" {
		err = errors.New("no access_token in answer")
	}
	return res.AccessToken, err
}

func openBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	default:
		return exec.Command("xdg-open", u).Start()
	}
}
