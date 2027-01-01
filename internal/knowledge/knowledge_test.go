// SPDX-License-Identifier: GPL-3.0-or-later

package knowledge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSearch(t *testing.T) {
	x := New("testdata/kb", []string{"rules", "references"})
	hits, total, err := x.Search("heavy locks", 5)
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || hits[0].File != "rules/resources.md" || hits[0].Heading != "Resources > Heavy runs" {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[0].StartLine != 10 || hits[0].EndLine != 14 {
		t.Errorf("lines %d-%d", hits[0].StartLine, hits[0].EndLine)
	}
	if len(hits[0].Excerpt) == 0 || !strings.Contains(hits[0].Excerpt[0], "shared heavy lock") {
		t.Errorf("excerpt = %q", hits[0].Excerpt)
	}
	for _, h := range hits {
		if strings.HasPrefix(h.File, "other/") {
			t.Errorf("a file outside the paths was indexed: %s", h.File)
		}
	}
	// The code block's comment is no heading: it stays in "Disk".
	hits, _, _ = x.Search("make clean", 1)
	if len(hits) != 1 || hits[0].Heading != "Resources > Disk" {
		t.Errorf("hits = %+v", hits)
	}
	// Front matter: its title names the text before the first heading.
	hits, _, _ = x.Search("intro machine", 1)
	if len(hits) != 1 || hits[0].Heading != "Shared resources" || hits[0].StartLine != 5 {
		t.Errorf("hits = %+v", hits)
	}
	if _, _, err := x.Search("the of", 3); err == nil {
		t.Error("a query of stop words was accepted")
	}
	hits, total, _ = x.Search("nothingmatchesthis", 3)
	if len(hits) != 0 || total != 0 {
		t.Errorf("hits = %+v", hits)
	}
}

func TestGet(t *testing.T) {
	x := New("testdata/kb", []string{"rules", "references"})
	secs, _, err := x.Get("references/forgejo.md", "logs")
	if err != nil || len(secs) != 1 || !strings.Contains(strings.Join(secs[0].Lines, "\n"), "plain text") {
		t.Fatalf("secs=%+v err=%v", secs, err)
	}
	secs, outline, err := x.Get("./rules/resources.md", "")
	if err != nil || len(secs) != 4 || len(outline) != 4 {
		t.Errorf("secs=%d outline=%v err=%v", len(secs), outline, err)
	}
	if _, outline, err := x.Get("rules/resources.md", "nope"); err == nil || len(outline) == 0 {
		t.Error("a missing heading gave no error with the outline")
	}
	for _, f := range []string{"other/ignored.md", "../kb/rules/resources.md", "/etc/passwd", "rules/notes.txt"} {
		if _, _, err := x.Get(f, ""); err == nil {
			t.Errorf("%s was served", f)
		}
	}
}

func TestRefresh(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "rules"), 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rules", "a.md")
	if err := os.WriteFile(p, []byte("# A\n\nalpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x := New(dir, []string{"rules"})
	if _, total, _ := x.Search("beta", 1); total != 0 {
		t.Fatal("beta found before it was written")
	}
	if err := os.WriteFile(p, []byte("# A\n\nbeta now\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	x.built = time.Time{}
	if _, total, _ := x.Search("beta", 1); total != 1 {
		t.Error("the change was not indexed")
	}
	// A symbolic link out of the checkout is not followed.
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "rules", "link.md")); err == nil {
		x.built = time.Time{}
		if _, _, err := x.Get("rules/link.md", ""); err == nil {
			t.Error("a symbolic link was indexed")
		}
	}
	// Nor an intermediate directory link in a configured path.
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "rules"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "rules", "secret.md"), []byte("# S\n\nsecretword\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "docs")); err == nil {
		y := New(dir, []string{"docs/rules"})
		if _, total, _ := y.Search("secretword", 1); total != 0 {
			t.Error("a file outside the checkout was indexed through a directory link")
		}
	}
	if _, _, err := New("", nil).Search("x", 1); err == nil {
		t.Error("no error without a directory")
	}
}

func TestTokens(t *testing.T) {
	got := strings.Join(tokens("The go-sdk's Runs of vault.yml, failing"), " ")
	if got != "go-sdk go sdk run vault.yml vault yml fail" {
		t.Errorf("tokens = %q", got)
	}
}
