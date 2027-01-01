// SPDX-License-Identifier: GPL-3.0-or-later

// Package config reads the settings of agent-mcp: the environment first, then an optional
// JSON file, then defaults for what the server can find out itself. The Forgejo token is
// never in the file: it comes from FORGEJO_TOKEN or from the key file of the fj command.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// File is the optional configuration file. Every key is optional; an environment variable of
// the same setting wins over it. Unknown keys are refused, so a typo does not go unnoticed.
type File struct {
	ForgejoURL         string   `json:"forgejo_url"`
	FjKeysFile         string   `json:"fj_keys_file"`
	KnowledgeDir       string   `json:"knowledge_dir"`
	KnowledgePaths     []string `json:"knowledge_paths"`
	MulticaBin         string   `json:"multica_bin"`
	MulticaWorkspaceID string   `json:"multica_workspace_id"`
	HeavyLock          string   `json:"heavy_lock"`
	DisabledTools      []string `json:"disabled_tools"`
}

// Config is the resolved configuration.
type Config struct {
	// ForgejoURL is the base URL of the Forgejo instance, without /api/v1.
	ForgejoURL string
	// ForgejoToken is the API token; empty means anonymous requests.
	ForgejoToken string
	// TokenSource says where the token came from, for messages (never the token itself).
	TokenSource string
	// KnowledgeDir is the checkout of the knowledge repository; empty disables the search.
	KnowledgeDir string
	// KnowledgePaths are the directories of KnowledgeDir that are searched.
	KnowledgePaths []string
	// MulticaBin is the multica command; MulticaWorkspaceID, when set, is passed to it.
	MulticaBin         string
	MulticaWorkspaceID string
	// HeavyLock is the lock file of heavy runs; empty runs them without a lock.
	HeavyLock string
	// Disabled names tools that are not offered.
	Disabled map[string]bool
}

// Env is the environment lookup, os.LookupEnv outside tests.
type Env func(string) (string, bool)

// Load resolves the configuration from env and the file at AGENT_MCP_CONFIG, else
// $XDG_CONFIG_HOME/agent-mcp/config.json (or ~/.config/agent-mcp/config.json) when it exists.
func Load(env Env) (*Config, error) {
	get := func(k string) string { v, _ := env(k); return strings.TrimSpace(v) }
	home := get("HOME")

	var f File
	path := get("AGENT_MCP_CONFIG")
	explicit := path != ""
	if !explicit {
		base := get("XDG_CONFIG_HOME")
		if base == "" && home != "" {
			base = filepath.Join(home, ".config")
		}
		if base != "" {
			path = filepath.Join(base, "agent-mcp", "config.json")
		}
	}
	if path != "" {
		data, err := os.ReadFile(path) // #nosec G304 -- the operator's own configuration file
		switch {
		case err == nil:
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&f); err != nil {
				return nil, fmt.Errorf("config file %s: %w", path, err)
			}
		case errors.Is(err, os.ErrNotExist) && !explicit:
		default:
			return nil, fmt.Errorf("config file: %w", err)
		}
	}

	pick := func(envKey, fileValue string) string {
		if v := get(envKey); v != "" {
			return v
		}
		return strings.TrimSpace(fileValue)
	}
	c := &Config{
		ForgejoURL:         strings.TrimRight(pick("FORGEJO_URL", f.ForgejoURL), "/"),
		KnowledgeDir:       pick("AGENT_KNOWLEDGE_DIR", f.KnowledgeDir),
		MulticaBin:         pick("MULTICA_BIN", f.MulticaBin),
		MulticaWorkspaceID: pick("MULTICA_WORKSPACE_ID", f.MulticaWorkspaceID),
		HeavyLock:          pick("STUDIO_HEAVY_LOCK", f.HeavyLock),
		Disabled:           map[string]bool{},
	}
	if c.MulticaBin == "" {
		c.MulticaBin = "multica"
	}
	c.KnowledgePaths = f.KnowledgePaths
	if v := get("AGENT_KNOWLEDGE_PATHS"); v != "" {
		c.KnowledgePaths = splitList(v)
	}
	if len(c.KnowledgePaths) == 0 {
		c.KnowledgePaths = []string{"rules", "references"}
	}
	disabled := f.DisabledTools
	if v, ok := env("AGENT_MCP_DISABLED_TOOLS"); ok {
		disabled = splitList(v)
	}
	for _, t := range disabled {
		c.Disabled[t] = true
	}

	keys := pick("FJ_KEYS_FILE", f.FjKeysFile)
	if keys == "" {
		base := get("XDG_DATA_HOME")
		if base == "" && home != "" {
			base = filepath.Join(home, ".local", "share")
		}
		if base != "" {
			keys = filepath.Join(base, "forgejo-cli", "keys.json")
		}
	}
	if err := c.resolveForgejo(get("FORGEJO_TOKEN"), keys); err != nil {
		return nil, err
	}
	return c, nil
}

// resolveForgejo settles the URL and the token: FORGEJO_TOKEN, else the token fj keeps for
// the URL's host. Without a URL, fj's only host (or its default_ssh host) is taken.
func (c *Config) resolveForgejo(token, keysFile string) error {
	hosts := map[string]string{}
	var defaultHosts []string
	if keysFile != "" {
		var err error
		hosts, defaultHosts, err = readFjKeys(keysFile)
		if err != nil {
			return err
		}
	}
	if c.ForgejoURL == "" {
		switch {
		case len(hosts) == 1:
			for h := range hosts {
				c.ForgejoURL = "https://" + h
			}
		case len(defaultHosts) == 1 && hosts[defaultHosts[0]] != "":
			c.ForgejoURL = "https://" + defaultHosts[0]
		}
	}
	if c.ForgejoURL != "" {
		u, err := url.Parse(c.ForgejoURL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("FORGEJO_URL is not an http(s) URL")
		}
		// No credentials, query or fragment in it: the URL is printed and logged.
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("FORGEJO_URL must be a plain base URL (no user, query or fragment)")
		}
		if token == "" {
			token = hosts[u.Host]
			if token != "" {
				c.TokenSource = "fj keys file" // #nosec G101 -- where the token came from, not a token
			}
		} else {
			c.TokenSource = "FORGEJO_TOKEN" // #nosec G101 -- the variable's name, not a token
		}
	}
	if token != "" && strings.HasPrefix(c.ForgejoURL, "http://") {
		return errors.New("FORGEJO_URL is http: a token is sent over https only")
	}
	c.ForgejoToken = token
	return nil
}

// readFjKeys reads fj's keys.json: {"hosts": {"<host>": {"token": "…", "type": "…"}},
// "default_ssh": ["<host>"]}. A missing file is no error.
func readFjKeys(path string) (map[string]string, []string, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- fj's key file of the same account
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil, nil
	}
	if err != nil {
		return nil, nil, errors.New("fj keys file: cannot be read")
	}
	var keys struct {
		Hosts map[string]struct {
			Token string `json:"token"`
		} `json:"hosts"`
		DefaultSSH []string `json:"default_ssh"`
	}
	if err := json.Unmarshal(data, &keys); err != nil {
		// The error of encoding/json may quote the file's content: never pass it on.
		return nil, nil, errors.New("fj keys file: not valid JSON")
	}
	hosts := map[string]string{}
	for h, v := range keys.Hosts {
		if v.Token != "" {
			hosts[h] = v.Token
		}
	}
	return hosts, keys.DefaultSSH, nil
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == ':' }) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Describe lists the settings for `agent-mcp config`, with the token only as present or not.
func (c *Config) Describe() string {
	var b strings.Builder
	line := func(k, v string) {
		if v == "" {
			v = "(unset)"
		}
		fmt.Fprintf(&b, "%-22s %s\n", k, v)
	}
	line("forgejo_url", c.ForgejoURL)
	tok := "(none: anonymous)"
	if c.ForgejoToken != "" {
		tok = "set, from " + c.TokenSource
	}
	line("forgejo_token", tok)
	line("knowledge_dir", c.KnowledgeDir)
	line("knowledge_paths", strings.Join(c.KnowledgePaths, ","))
	line("multica_bin", c.MulticaBin)
	line("multica_workspace_id", c.MulticaWorkspaceID)
	line("heavy_lock", c.HeavyLock)
	var d []string
	for t := range c.Disabled {
		d = append(d, t)
	}
	sort.Strings(d)
	line("disabled_tools", strings.Join(d, ","))
	return b.String()
}
