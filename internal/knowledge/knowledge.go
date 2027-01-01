// SPDX-License-Identifier: GPL-3.0-or-later

// Package knowledge searches a checkout of Markdown notes: the files are cut into sections at
// their headings, and a query ranks the sections with BM25 (no external service, no
// embeddings). The index is rebuilt when a file changes.
package knowledge

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Section is one heading's text of a file.
type Section struct {
	File      string // path relative to the checkout, with slashes
	Heading   string // the heading path, "Title > Section > Subsection"
	Title     string // the section's own heading
	StartLine int    // 1-based, the heading's line (1 for the text before the first heading)
	EndLine   int
	Lines     []string
	terms     map[string]int
	length    int
}

// Index is the searchable state of a checkout.
type Index struct {
	dir   string
	paths []string

	mu       sync.Mutex
	stamp    string
	sections []*Section
	df       map[string]int
	avgLen   float64
	built    time.Time
}

// New returns an index of the Markdown files under dir's paths (directories or files).
func New(dir string, paths []string) *Index {
	return &Index{dir: dir, paths: paths}
}

// Hit is a ranked section.
type Hit struct {
	*Section
	Score   float64
	Excerpt []string
}

// Search returns the best sections for query, at most limit, and how many matched at all.
func (x *Index) Search(query string, limit int) ([]Hit, int, error) {
	if err := x.refresh(); err != nil {
		return nil, 0, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	q := tokens(query)
	if len(q) == 0 {
		return nil, 0, errors.New("the query has no searchable words")
	}
	seen := map[string]bool{}
	var uniq []string
	for _, t := range q {
		if !seen[t] {
			seen[t] = true
			uniq = append(uniq, t)
		}
	}
	const k1, b = 1.2, 0.75
	n := float64(len(x.sections))
	var hits []Hit
	for _, s := range x.sections {
		var score float64
		matched := 0
		for _, t := range uniq {
			tf := float64(s.terms[t])
			if tf == 0 {
				continue
			}
			matched++
			df := float64(x.df[t])
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			score += idf * tf * (k1 + 1) / (tf + k1*(1-b+b*float64(s.length)/x.avgLen))
		}
		if score == 0 {
			continue
		}
		// A section with every word of the query ranks above one with only the rarest.
		score *= 1 + float64(matched)/float64(len(uniq))
		hits = append(hits, Hit{Section: s, Score: score})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	total := len(hits)
	if len(hits) > limit {
		hits = hits[:limit]
	}
	for i := range hits {
		hits[i].Excerpt = excerpt(hits[i].Lines, uniq, 3)
	}
	return hits, total, nil
}

// Get returns the sections of file whose heading matches heading (case-insensitive: the
// whole heading path, the section's own heading, or a part of it, in that order); with an
// empty heading, every section of the file.
func (x *Index) Get(file, heading string) ([]*Section, []string, error) {
	if err := x.refresh(); err != nil {
		return nil, nil, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	file = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(file)), "./")
	var of []*Section
	for _, s := range x.sections {
		if s.File == file {
			of = append(of, s)
		}
	}
	if len(of) == 0 {
		return nil, nil, fmt.Errorf("no indexed file %q (knowledge_search shows the files)", file)
	}
	var outline []string
	for _, s := range of {
		outline = append(outline, s.Heading)
	}
	if heading == "" {
		return of, outline, nil
	}
	h := strings.ToLower(strings.TrimSpace(strings.TrimLeft(heading, "# ")))
	for _, match := range []func(*Section) bool{
		func(s *Section) bool { return strings.ToLower(s.Heading) == h },
		func(s *Section) bool { return strings.ToLower(s.Title) == h },
		func(s *Section) bool { return strings.Contains(strings.ToLower(s.Title), h) },
		func(s *Section) bool { return strings.Contains(strings.ToLower(s.Heading), h) },
	} {
		var found []*Section
		for _, s := range of {
			if match(s) {
				found = append(found, s)
			}
		}
		if len(found) > 0 {
			return found, outline, nil
		}
	}
	return nil, outline, fmt.Errorf("no heading %q in %s", heading, file)
}

// Files returns how many files and sections the index holds.
func (x *Index) Files() (files, sections int, err error) {
	if err := x.refresh(); err != nil {
		return 0, 0, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	seen := map[string]bool{}
	for _, s := range x.sections {
		seen[s.File] = true
	}
	return len(seen), len(x.sections), nil
}

type file struct {
	rel  string
	size int64
}

// Budgets of the index: a checkout of notes is small; these only stop a mistake (a dump in
// the wrong directory) from filling the memory.
const (
	maxFileBytes  = 2 << 20
	maxTotalBytes = 32 << 20
	maxFiles      = 5000
)

// refresh rebuilds the index when the set of files or a modification time changed; a walk
// of a few hundred files is cheap, so it runs on every call (at most once a second).
func (x *Index) refresh() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.dir == "" {
		return errors.New("no knowledge checkout configured (AGENT_KNOWLEDGE_DIR)")
	}
	if time.Since(x.built) < time.Second && x.sections != nil {
		return nil
	}
	// Every walk and open goes through the root: nothing outside the checkout is read, even
	// through a symbolic link or a file swapped for one.
	root, err := os.OpenRoot(x.dir)
	if err != nil {
		return errors.New("the knowledge checkout (AGENT_KNOWLEDGE_DIR) cannot be opened")
	}
	defer func() { _ = root.Close() }()
	files, stamp, err := x.walk(root)
	if err != nil {
		return err
	}
	x.built = time.Now()
	if stamp == x.stamp && x.sections != nil {
		return nil
	}
	var sections []*Section
	for _, f := range files {
		s, err := parse(root, f.rel)
		if err != nil {
			return err
		}
		sections = append(sections, s...)
	}
	df := map[string]int{}
	total := 0
	for _, s := range sections {
		total += s.length
		for t := range s.terms {
			df[t]++
		}
	}
	x.sections, x.df, x.stamp = sections, df, stamp
	x.avgLen = 1
	if len(sections) > 0 && total > 0 {
		x.avgLen = float64(total) / float64(len(sections))
	}
	return nil
}

func (x *Index) walk(root *os.Root) ([]file, string, error) {
	fsys := root.FS()
	var files []file
	var stamp strings.Builder
	var total int64
	for _, p := range x.paths {
		base := path.Clean(strings.TrimPrefix(filepath.ToSlash(p), "/"))
		if !fs.ValidPath(base) {
			continue
		}
		err := fs.WalkDir(fsys, base, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") && name != base {
					return fs.SkipDir
				}
				return nil
			}
			// Symbolic links are not followed: the index stays inside the checkout.
			if !d.Type().IsRegular() || !strings.EqualFold(path.Ext(name), ".md") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.Size() > maxFileBytes || total+info.Size() > maxTotalBytes || len(files) == maxFiles {
				return nil
			}
			total += info.Size()
			files = append(files, file{rel: name, size: info.Size()})
			fmt.Fprintf(&stamp, "%s %d %d\n", name, info.Size(), info.ModTime().UnixNano())
			return nil
		})
		if err != nil {
			return nil, "", fmt.Errorf("knowledge checkout: %w", unwrapPath(err))
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	return files, stamp.String(), nil
}

func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Path, pe.Err)
	}
	return err
}

// parse cuts a Markdown file into sections at its ATX headings (outside fenced code). YAML
// front matter is skipped; its title, if any, names the text before the first heading.
func parse(root *os.Root, rel string) ([]*Section, error) {
	fh, err := root.Open(rel)
	if err != nil {
		return nil, fmt.Errorf("knowledge checkout: %w", unwrapPath(err))
	}
	defer func() { _ = fh.Close() }()
	if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, nil
	}
	sc := bufio.NewScanner(io.LimitReader(fh, maxFileBytes))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)

	var sections []*Section
	var stack []string // heading texts by level (index 0: level 1)
	cur := &Section{File: rel, Heading: rel, Title: "", StartLine: 1}
	fence := ""
	lineNo := 0
	inFront := false
	frontTitle := ""
	flush := func(end int) {
		cur.EndLine = end
		body := cur.Lines
		if cur.Title != "" && len(body) > 0 && strings.HasPrefix(body[0], "#") {
			body = body[1:]
		}
		if hasText(body) {
			sections = append(sections, cur)
		}
	}
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		if lineNo == 1 && strings.TrimSpace(line) == "---" {
			inFront = true
			continue
		}
		if inFront {
			if t := strings.TrimSpace(line); t == "---" || t == "..." {
				inFront = false
				cur.StartLine = lineNo + 1
				if frontTitle != "" {
					cur.Title, cur.Heading = frontTitle, frontTitle
				}
			} else if v, ok := strings.CutPrefix(line, "title:"); ok {
				frontTitle = strings.Trim(strings.TrimSpace(v), `"'`)
			}
			continue
		}
		trimmed := strings.TrimLeft(line, " ")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			cur.Lines = append(cur.Lines, line)
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			cur.Lines = append(cur.Lines, line)
			continue
		}
		if level, title, ok := heading(line); ok {
			flush(lineNo - 1)
			if level > len(stack) {
				for len(stack) < level-1 {
					stack = append(stack, "")
				}
				stack = append(stack, title)
			} else {
				stack = append(stack[:level-1], title)
			}
			var parts []string
			for _, s := range stack {
				if s != "" {
					parts = append(parts, s)
				}
			}
			cur = &Section{File: rel, Heading: strings.Join(parts, " > "), Title: title, StartLine: lineNo}
			cur.Lines = append(cur.Lines, line)
			continue
		}
		cur.Lines = append(cur.Lines, line)
	}
	if sc.Err() != nil {
		// A line over 1 MiB: no notes file; it is left out rather than failing the index.
		return nil, nil
	}
	flush(lineNo)
	for _, s := range sections {
		s.terms = map[string]int{}
		n := 0
		for _, line := range s.Lines {
			for _, t := range tokens(line) {
				s.terms[t]++
				n++
			}
		}
		// The heading path and the file name count twice more: they say what a section is about.
		extra := tokens(s.Heading + " " + strings.TrimSuffix(path.Base(rel), ".md"))
		for i := 0; i < 2; i++ {
			for _, t := range extra {
				s.terms[t]++
				n++
			}
		}
		s.length = n
	}
	return sections, nil
}

func heading(line string) (int, string, bool) {
	if len(line) == 0 || line[0] != '#' {
		return 0, "", false
	}
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level > 6 || (level < len(line) && line[level] != ' ' && line[level] != '\t') {
		return 0, "", false
	}
	title := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(line[level:]), "#"))
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}

func hasText(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return true
		}
	}
	return false
}

// stop words of English that say nothing about a section.
var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and are as at be but by do does for from has have how
	i if in into is it its may me my no not of on or our so than that the their them then there
	these they this to was we were what when where which who why will with you your`) {
		stop[w] = true
	}
}

// tokens lowercases s and splits it into words of letters and digits; a word with a dash or
// a dot inside ("go-sdk", "vault.yml") also yields its parts.
func tokens(s string) []string {
	var out []string
	add := func(w string) {
		if len(w) > 1 && !stop[w] {
			out = append(out, stem(w))
		}
	}
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '.' && r != '_'
	}) {
		f = strings.Trim(f, "-._")
		if f == "" {
			continue
		}
		parts := strings.FieldsFunc(f, func(r rune) bool { return r == '-' || r == '.' || r == '_' })
		if len(parts) > 1 {
			add(f)
		}
		for _, p := range parts {
			add(p)
		}
	}
	return out
}

// stem folds the common English plural and verb endings, enough for "runs"/"run",
// "failures"/"failure" and "locking"/"lock" to meet.
func stem(w string) string {
	switch {
	case len(w) > 5 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 5 && strings.HasSuffix(w, "ing"):
		return w[:len(w)-3]
	case len(w) > 4 && strings.HasSuffix(w, "ed") && !strings.HasSuffix(w, "eed"):
		return w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us"):
		return w[:len(w)-1]
	}
	return w
}

// excerpt picks up to n lines of the section with the most query words, in file order.
func excerpt(lines, q []string, n int) []string {
	type scored struct {
		i, score int
	}
	var best []scored
	for i, l := range lines {
		if i == 0 && strings.HasPrefix(l, "#") {
			continue
		}
		set := map[string]bool{}
		for _, t := range tokens(l) {
			set[t] = true
		}
		s := 0
		for _, t := range q {
			if set[t] {
				s++
			}
		}
		if s > 0 {
			best = append(best, scored{i, s})
		}
	}
	sort.SliceStable(best, func(a, b int) bool { return best[a].score > best[b].score })
	if len(best) > n {
		best = best[:n]
	}
	sort.Slice(best, func(a, b int) bool { return best[a].i < best[b].i })
	var out []string
	for _, b := range best {
		out = append(out, strings.TrimSpace(lines[b.i]))
	}
	if len(out) == 0 {
		for _, l := range lines[1:] {
			if t := strings.TrimSpace(l); t != "" {
				out = append(out, t)
				break
			}
		}
	}
	return out
}
