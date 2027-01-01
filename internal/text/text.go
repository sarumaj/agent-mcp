// SPDX-License-Identifier: GPL-3.0-or-later

// Package text trims what the tools return: ANSI escapes out, long lines and long outputs cut
// with a note that says so, so that an agent never reads more than a tool's cap.
package text

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ansi matches CSI sequences (colours, cursor moves), OSC sequences (titles, links) and the
// two-byte escapes that remain.
var ansi = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// StripANSI removes terminal escape sequences and the carriage returns of progress bars (a
// line redrawn with \r keeps only its last state).
func StripANSI(s string) string {
	s = ansi.ReplaceAllString(s, "")
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		if rest := s[i+1:]; rest != "" {
			s = rest
		} else {
			s = strings.TrimRight(s, "\r")
			if j := strings.LastIndexByte(s, '\r'); j >= 0 {
				s = s[j+1:]
			}
		}
	}
	return s
}

// Cut shortens s to at most n bytes (on a rune boundary) and marks the cut with "…".
func Cut(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	cut := n - len("…")
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// OneLine folds whitespace (newlines too) into single spaces and cuts the result to n bytes:
// for excerpts of comments and descriptions in a list.
func OneLine(s string, n int) string {
	return Cut(strings.Join(strings.Fields(s), " "), n)
}

// Builder collects a tool's output up to a byte cap. Past the cap it drops what is written
// and String ends with a note of how much was left out.
type Builder struct {
	max     int
	b       strings.Builder
	dropped int
}

// NewBuilder returns a Builder that keeps at most max bytes.
func NewBuilder(max int) *Builder { return &Builder{max: max} }

// Printf appends formatted text, as far as the cap allows (whole lines where it can).
func (w *Builder) Printf(format string, args ...any) {
	w.WriteString(fmt.Sprintf(format, args...))
}

// WriteString appends s, as far as the cap allows (the closing note included in the cap).
func (w *Builder) WriteString(s string) {
	if w.dropped > 0 {
		w.dropped += len(s)
		return
	}
	room := w.max - w.b.Len()
	if len(s) <= room {
		w.b.WriteString(s)
		return
	}
	// Past the cap: keep what fits beside the note, whole lines where it can.
	room -= noteRoom
	if room < 0 {
		room = 0
	}
	keep := s[:room]
	if i := strings.LastIndexByte(keep, '\n'); i >= 0 {
		keep = keep[:i+1]
	} else {
		for len(keep) > 0 && !utf8.RuneStart(s[len(keep)]) {
			keep = keep[:len(keep)-1]
		}
	}
	w.b.WriteString(keep)
	w.dropped += len(s) - len(keep)
}

// noteRoom is kept free for the closing note once the cap is reached.
const noteRoom = 80

// Truncated reports whether anything was left out.
func (w *Builder) Truncated() bool { return w.dropped > 0 }

// String returns the text, with a closing note when the cap cut it.
func (w *Builder) String() string {
	if w.dropped == 0 {
		return w.b.String()
	}
	s := w.b.String()
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s + fmt.Sprintf("[truncated: %d more bytes left out (cap %d bytes)]\n", w.dropped, w.max)
}

// Lines reads r line by line and calls fn with each line cut to max bytes (the rest of a
// longer line is skipped, never the lines after it). Each string is its own copy. It returns
// the read error other than io.EOF.
func Lines(r io.Reader, max int, fn func(string)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var cur []byte
	long := false
	for {
		chunk, err := br.ReadSlice('\n')
		if len(cur) < max+4 {
			n := min(len(chunk), max+4-len(cur))
			cur = append(cur, chunk[:n]...)
			if n < len(chunk) {
				long = true
			}
		} else if len(chunk) > 0 {
			long = true
		}
		switch {
		case err == bufio.ErrBufferFull:
			continue
		case err != nil && len(cur) == 0:
			if err == io.EOF {
				return nil
			}
			return err
		}
		line := strings.TrimRight(string(cur), "\r\n")
		if long || len(line) > max {
			line = Cut(line, max)
		}
		fn(line)
		cur, long = cur[:0], false
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}
