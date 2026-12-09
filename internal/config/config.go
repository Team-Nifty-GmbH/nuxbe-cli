// Package config keeps the instance profiles in ~/.config/nuxbe/config.yaml
// and their tokens in the system keychain, never in the file.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/zalando/go-keyring"
	"gopkg.in/yaml.v3"
)

const keyringService = "nuxbe-cli"

// Profile names end up in cache paths: no separators, no dots in front.
var profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)

func ValidName(name string) bool { return profileName.MatchString(name) }

type Profile struct {
	URL string `yaml:"url"`
}

type Config struct {
	Default  string             `yaml:"default,omitempty"`
	Profiles map[string]Profile `yaml:"profiles"`

	path string
	// Skipped lists profiles from the file that are no longer accepted.
	Skipped []string `yaml:"-"`
	skipped map[string]Profile
}

// Dir is the config directory: $NUXBE_CONFIG_DIR, else ~/.config/nuxbe
// (%AppData%\nuxbe on Windows).
func Dir() (string, error) {
	if d := os.Getenv("NUXBE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	if runtime.GOOS == "windows" {
		d, err := os.UserConfigDir()
		return filepath.Join(d, "nuxbe"), err
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "nuxbe"), nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".config", "nuxbe"), err
}

// CacheDir holds the cached manifests: $NUXBE_CACHE_DIR, else the user cache dir.
func CacheDir() (string, error) {
	if d := os.Getenv("NUXBE_CACHE_DIR"); d != "" {
		return d, nil
	}
	d, err := os.UserCacheDir()
	return filepath.Join(d, "nuxbe"), err
}

func Load() (*Config, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	c := &Config{Profiles: map[string]Profile{}, path: filepath.Join(dir, "config.yaml")}
	b, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", c.path, err)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]Profile{}
	}
	for n, pr := range c.Profiles {
		var why string
		if !ValidName(n) {
			why = fmt.Sprintf("%q: invalid name", n)
		} else if _, err := checkURL(pr.URL); err != nil {
			why = fmt.Sprintf("%s: %v", n, err)
		} else {
			continue
		}
		// Kept in the file, so the user can fix it by hand.
		c.Skipped = append(c.Skipped, why)
		if c.skipped == nil {
			c.skipped = map[string]Profile{}
		}
		c.skipped[n] = pr
		delete(c.Profiles, n)
		if c.Default == n {
			c.Default = ""
		}
	}
	return c, nil
}

func (c *Config) Save() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	out := *c
	out.Profiles = map[string]Profile{}
	for n, pr := range c.skipped {
		out.Profiles[n] = pr
	}
	for n, pr := range c.Profiles {
		out.Profiles[n] = pr
	}
	b, err := yaml.Marshal(&out)
	if err != nil {
		return err
	}
	return os.WriteFile(c.path, b, 0o600)
}

func (c *Config) Names() []string {
	names := make([]string, 0, len(c.Profiles))
	for n := range c.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Set adds or changes a profile; the first one becomes the default.
func (c *Config) Set(name, rawURL string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid profile name %q (letters, digits, - and _)", name)
	}
	u, err := checkURL(rawURL)
	if err != nil {
		return err
	}
	c.Profiles[name] = Profile{URL: u}
	if c.Default == "" {
		c.Default = name
	}
	return nil
}

func checkURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimRight(rawURL, "/"))
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid url %q, expected https://host", rawURL)
	}
	switch u.Scheme {
	case "https":
	case "http":
		// Tokens in clear text only to this machine.
		if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" && h != "::1" {
			return "", fmt.Errorf("refusing http for %s, use https", h)
		}
	default:
		return "", fmt.Errorf("invalid url %q, expected https://host", rawURL)
	}
	return u.String(), nil
}

func (c *Config) Remove(name string) {
	delete(c.Profiles, name)
	if c.Default == name {
		c.Default = ""
		if names := c.Names(); len(names) > 0 {
			c.Default = names[0]
		}
	}
}

// Resolve picks the profiles a command runs against: all of them, the named
// ones (comma separated) or the default.
func (c *Config) Resolve(instance string, all bool) ([]string, error) {
	if all {
		if len(c.Profiles) == 0 {
			return nil, errors.New("no profiles, run: nuxbe login <profile> --url https://<host>")
		}
		return c.Names(), nil
	}
	if instance == "" {
		instance = os.Getenv("NUXBE_INSTANCE")
	}
	if instance == "" {
		instance = c.Default
	}
	if instance == "" {
		return nil, errors.New("no default profile, run: nuxbe login <profile> --url https://<host>")
	}
	var out []string
	for _, n := range strings.Split(instance, ",") {
		n = strings.TrimSpace(n)
		if _, ok := c.Profiles[n]; !ok {
			return nil, fmt.Errorf("unknown profile %q (see: nuxbe profiles)", n)
		}
		out = append(out, n)
	}
	return out, nil
}

// Token reads the token of a profile. NUXBE_TOKEN wins, for CI and agents
// without a keychain.
func Token(profile string) (string, error) {
	if t := os.Getenv("NUXBE_TOKEN"); t != "" {
		return t, nil
	}
	t, err := keyring.Get(keyringService, profile)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("not logged in to %q, run: nuxbe login %s", profile, profile)
	}
	return t, err
}

// HasStoredToken reports whether the keychain holds a token for the profile.
func HasStoredToken(profile string) bool {
	_, err := keyring.Get(keyringService, profile)
	return err == nil
}

func SetToken(profile, token string) error { return keyring.Set(keyringService, profile, token) }

func DeleteToken(profile string) error {
	err := keyring.Delete(keyringService, profile)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}
