// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("FORGEJO_URL", "https://git.example.org")
	t.Setenv("FORGEJO_TOKEN", "do-not-print")
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "dev" {
		t.Errorf("version: %d %q", code, out.String())
	}
	out.Reset()
	if code := run([]string{"config"}, &out, &errb); code != 0 || strings.Contains(out.String(), "do-not-print") ||
		!strings.Contains(out.String(), "set, from FORGEJO_TOKEN") {
		t.Errorf("config: %d\n%s", code, out.String())
	}
	if code := run([]string{"bogus"}, &out, &errb); code != 2 {
		t.Errorf("bogus: %d", code)
	}
}
