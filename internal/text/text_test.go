// SPDX-License-Identifier: GPL-3.0-or-later

package text

import (
	"strings"
	"testing"
	"unicode/utf8"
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
	w := NewBuilder(200)
	w.WriteString(strings.Repeat("a", 90) + "\n")
	w.WriteString("line two\nline three " + strings.Repeat("b", 100) + "\n")
	w.Printf("%s\n", strings.Repeat("x", 50))
	out := w.String()
	if !w.Truncated() || !strings.HasSuffix(strings.SplitN(out, "[truncated:", 2)[0], "line two\n") {
		t.Errorf("out = %q", out)
	}
	if strings.Contains(out, "three") || len(out) > 200 {
		t.Errorf("%d bytes: %q", len(out), out)
	}
	// One long line: cut on a rune boundary, within the cap.
	w = NewBuilder(100)
	w.WriteString(strings.Repeat("ä", 100))
	if out := w.String(); len(out) > 100 || !utf8.ValidString(out) {
		t.Errorf("%d bytes, valid %v", len(out), utf8.ValidString(out))
	}
	w = NewBuilder(100)
	w.WriteString("short")
	if w.Truncated() || w.String() != "short" {
		t.Errorf("out = %q", w.String())
	}
}

func TestLines(t *testing.T) {
	long := strings.Repeat("y", 200<<10)
	in := "one\r\n" + long + "\nthree\nlast"
	var got []string
	if err := Lines(strings.NewReader(in), 10, func(l string) { got = append(got, l) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0] != "one" || got[1] != "yyyyyyy…" || got[2] != "three" || got[3] != "last" {
		t.Errorf("got %q", got)
	}
}
