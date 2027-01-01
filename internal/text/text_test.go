// SPDX-License-Identifier: GPL-3.0-or-later

package text

import (
	"strings"
	"testing"
)

func TestStripANSI(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[31mred\x1b[0m":          "red",
		"\x1b]8;;http://x\x07link":    "link",
		"10%\r50%\r100%":              "100%",
		"done\r":                      "done",
		"plain":                       "plain",
		"\x1b[?25l\x1b[2Kprogress ok": "progress ok",
	} {
		if got := StripANSI(in); got != want {
			t.Errorf("StripANSI(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCut(t *testing.T) {
	if got := Cut("äöüß", 5); got != "ä…" {
		t.Errorf("Cut = %q", got)
	}
	if got := Cut("abcdef", 5); got != "ab…" {
		t.Errorf("Cut = %q", got)
	}
	if got := OneLine("a\n\n b  c", 100); got != "a b c" {
		t.Errorf("OneLine = %q", got)
	}
}

func TestBuilder(t *testing.T) {
	w := NewBuilder(20)
	w.WriteString("line one\n")
	w.WriteString("line two\nline three\n")
	w.Printf("%s\n", strings.Repeat("x", 50))
	out := w.String()
	if !w.Truncated() || !strings.HasPrefix(out, "line one\nline two\n") || !strings.Contains(out, "[truncated:") {
		t.Errorf("out = %q", out)
	}
	if strings.Contains(out, "three") {
		t.Errorf("a cut line is shown: %q", out)
	}
	w = NewBuilder(100)
	w.WriteString("short")
	if w.Truncated() || w.String() != "short" {
		t.Errorf("out = %q", w.String())
	}
}
