// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func envOf(m map[string]string) Env {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// fjKeys is the shape of fj's keys.json.
const fjKeys = `{"aliases":{},"default_ssh":["git.example.org"],
"hosts":{"git.example.org":{"token":"fj-secret","type":"Application"}}}`

func TestDefaultsFromFjKeys(t *testing.T) {
	home := t.TempDir()
	keys := filepath.Join(home, ".local", "share", "forgejo-cli", "keys.json")
	if err := os.MkdirAll(filepath.Dir(keys), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keys, []byte(fjKeys), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(envOf(map[string]string{"HOME": home}))
	if err != nil {
		t.Fatal(err)
	}
	if c.ForgejoURL != "https://git.example.org" || c.ForgejoToken != "fj-secret" || c.TokenSource != "fj keys file" {
		t.Errorf("config = %+v", c)
	}
	if strings.Join(c.KnowledgePaths, ",") != "rules,references" || c.MulticaBin != "multica" || c.HeavyLock != "" {
		t.Errorf("defaults = %+v", c)
	}
	if d := c.Describe(); strings.Contains(d, "fj-secret") || !strings.Contains(d, "set, from fj keys file") {
		t.Errorf("Describe shows:\n%s", d)
	}

	// FORGEJO_TOKEN wins; another host's token is not sent to this one.
	c, err = Load(envOf(map[string]string{"HOME": home, "FORGEJO_TOKEN": "env-secret"}))
	if err != nil || c.ForgejoToken != "env-secret" || c.TokenSource != "FORGEJO_TOKEN" {
		t.Errorf("config = %+v, %v", c, err)
	}
	c, err = Load(envOf(map[string]string{"HOME": home, "FORGEJO_URL": "https://other.example.org/"}))
	if err != nil || c.ForgejoToken != "" || c.ForgejoURL != "https://other.example.org" {
		t.Errorf("config = %+v, %v", c, err)
	}
}

func TestFileAndEnv(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	if err := os.WriteFile(file, []byte(`{"knowledge_dir":"/kb","knowledge_paths":["docs"],
		"heavy_lock":"/file.lock","disabled_tools":["heavy_run"],"multica_workspace_id":"ws"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(envOf(map[string]string{"AGENT_MCP_CONFIG": file, "STUDIO_HEAVY_LOCK": "/env.lock", "FJ_KEYS_FILE": filepath.Join(dir, "none.json")}))
	if err != nil {
		t.Fatal(err)
	}
	if c.KnowledgeDir != "/kb" || c.KnowledgePaths[0] != "docs" || c.HeavyLock != "/env.lock" ||
		!c.Disabled["heavy_run"] || c.MulticaWorkspaceID != "ws" || c.ForgejoURL != "" {
		t.Errorf("config = %+v", c)
	}
	c, _ = Load(envOf(map[string]string{"AGENT_MCP_CONFIG": file, "AGENT_MCP_DISABLED_TOOLS": "", "AGENT_KNOWLEDGE_PATHS": "a, b"}))
	if len(c.Disabled) != 0 || strings.Join(c.KnowledgePaths, ",") != "a,b" {
		t.Errorf("env did not win: %+v", c)
	}
}

func TestErrorsNameNoSecret(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "keys.json")
	if err := os.WriteFile(bad, []byte(`{"hosts": {"h": {"token": "leaky-secret"`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(envOf(map[string]string{"FJ_KEYS_FILE": bad}))
	if err == nil || strings.Contains(err.Error(), "leaky") {
		t.Errorf("err = %v", err)
	}
	file := filepath.Join(dir, "config.json")
	if err := os.WriteFile(file, []byte(`{"forgejo_token":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(envOf(map[string]string{"AGENT_MCP_CONFIG": file})); err == nil {
		t.Error("a token in the config file was accepted")
	}
	if _, err := Load(envOf(map[string]string{"AGENT_MCP_CONFIG": filepath.Join(dir, "missing.json")})); err == nil {
		t.Error("a missing explicit config file was accepted")
	}
	for _, u := range []string{"ftp://x", "https://user:pw@git.example.org", "https://git.example.org/?a=b"} {
		if _, err := Load(envOf(map[string]string{"FORGEJO_URL": u})); err == nil || strings.Contains(err.Error(), "pw") {
			t.Errorf("%s: err = %v", u, err)
		}
	}
	if _, err := Load(envOf(map[string]string{"FORGEJO_URL": "http://git.example.org", "FORGEJO_TOKEN": "t"})); err == nil {
		t.Error("a token over http was accepted")
	}
}
