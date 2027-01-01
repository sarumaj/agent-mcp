// SPDX-License-Identifier: GPL-3.0-or-later

// Package heavy runs a command under the shared lock of heavy runs (flock(2) on one file, the
// lock `flock -w` takes), so that builds and test suites of several agents run one after
// another, and returns only what an agent needs of its output.
//
// It runs what the caller asked for, as the server's user: it is no sandbox. The MCP client's
// own approval of tool calls is the guard (see the README).
package heavy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

// Limits of heavy_run.
const (
	DefaultWait    = 3600 * time.Second
	DefaultTimeout = 3600 * time.Second
	MaxTimeout     = 6 * 3600 * time.Second
	tailLines      = 60
	maxMatches     = 40
	lineBytes      = 300
	outputBytes    = 24 << 10
)

// Request is one heavy run. Exactly one of Argv and Command is set: Argv is run as it is;
// Command is split into words (quotes and backslashes as a shell would, nothing else: no
// variables, globs, pipes or redirections) unless Shell is true, when it runs through sh -c.
type Request struct {
	Argv    []string
	Command string
	Shell   bool
	Cwd     string
	Wait    time.Duration
	Timeout time.Duration
	Lock    string // the lock file; empty runs without a lock
}

// Result is what heavy_run returns.
type Result struct {
	ExitCode   int
	Duration   time.Duration
	Waited     time.Duration
	LockNote   string
	TimedOut   bool
	TotalLines int
	Tail       []string
	Matches    []string // lines that look like failures, before the tail
	Err        error
}

// Run executes r. Errors that prevent the start are returned; a failed command is a Result
// with its exit code.
func Run(ctx context.Context, r Request) (*Result, error) {
	argv, err := r.argv()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(r.Cwd) {
		return nil, errors.New("cwd must be an absolute path")
	}
	if st, err := os.Stat(r.Cwd); err != nil || !st.IsDir() {
		return nil, errors.New("cwd is not a directory")
	}
	if r.Wait <= 0 {
		r.Wait = DefaultWait
	}
	if r.Timeout <= 0 {
		r.Timeout = DefaultTimeout
	}
	if r.Timeout > MaxTimeout {
		r.Timeout = MaxTimeout
	}
	res := &Result{}
	if r.Lock == "" {
		res.LockNote = "no lock: STUDIO_HEAVY_LOCK is not set, ran at once"
	} else {
		release, waited, err := acquire(ctx, r.Lock, r.Wait)
		res.Waited = waited
		if err != nil {
			return nil, err
		}
		defer release()
		res.LockNote = "lock " + r.Lock
		if waited >= time.Second {
			res.LockNote += fmt.Sprintf(", waited %s", waited.Round(time.Second))
		} else {
			res.LockNote += ", free at once"
		}
	}

	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- running the caller's command is this tool's purpose
	cmd.Dir = r.Cwd
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	start := time.Now()
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return nil, fmt.Errorf("start %s: %w", argv[0], unwrapExec(err))
	}
	_ = pw.Close()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		collect(pr, res)
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var waitErr error
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		res.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		// The whole process group: a test runner's children too.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case waitErr = <-done:
		case <-time.After(10 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			waitErr = <-done
		}
	}
	// A child that escaped the group may hold the pipe open: do not wait for it forever.
	go func() { time.Sleep(5 * time.Second); _ = pr.Close() }()
	wg.Wait()
	_ = pr.Close()
	res.Duration = time.Since(start)
	res.ExitCode = 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			res.ExitCode = ee.ExitCode()
		} else {
			res.ExitCode = -1
			res.Err = waitErr
		}
	}
	return res, nil
}

func unwrapExec(err error) error {
	var ee *exec.Error
	if errors.As(err, &ee) {
		return ee.Err
	}
	return err
}

func (r Request) argv() ([]string, error) {
	switch {
	case len(r.Argv) > 0 && r.Command != "":
		return nil, errors.New("give argv or command, not both")
	case len(r.Argv) > 0:
		if r.Shell {
			return nil, errors.New("shell applies to command only")
		}
		if r.Argv[0] == "" {
			return nil, errors.New("argv[0] is empty")
		}
		return r.Argv, nil
	case strings.TrimSpace(r.Command) == "":
		return nil, errors.New("give argv or command")
	case r.Shell:
		return []string{"/bin/sh", "-c", r.Command}, nil
	}
	return Split(r.Command)
}

// Split cuts a command line into words: spaces separate, single quotes keep everything,
// double quotes keep all but \" and \\, a backslash outside quotes keeps the next character.
// Shell operators are refused, not run: they would need shell=true.
func Split(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	in := false
	quote := rune(0)
	esc := false
	for _, c := range s {
		switch {
		case esc:
			cur.WriteRune(c)
			esc = false
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteRune(c)
			}
		case quote == '"':
			switch c {
			case '"':
				quote = 0
			case '\\':
				esc = true
			default:
				cur.WriteRune(c)
			}
		case c == '\\':
			esc, in = true, true
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == ' ' || c == '\t' || c == '\n':
			if in {
				words = append(words, cur.String())
				cur.Reset()
				in = false
			}
		case strings.ContainsRune("|&;<>()$`*?[]{}~", c) && (!in || c != '~'):
			return nil, fmt.Errorf("command has the shell character %q: pass argv, quote it, or set shell=true", c)
		default:
			cur.WriteRune(c)
			in = true
		}
	}
	if quote != 0 || esc {
		return nil, errors.New("command has an unclosed quote or a trailing backslash")
	}
	if in {
		words = append(words, cur.String())
	}
	if len(words) == 0 {
		return nil, errors.New("command is empty")
	}
	return words, nil
}

// acquire takes an exclusive flock(2) on path, polling until wait is over or ctx is done.
func acquire(ctx context.Context, path string, wait time.Duration) (func(), time.Duration, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o644) // #nosec G302 G304 -- a lock file shared with other accounts' flock
	if err != nil {
		f, err = os.Open(path) // #nosec G304 -- the configured lock file
		if err != nil {
			return nil, 0, fmt.Errorf("lock file %s: %w", path, unwrapPath(err))
		}
	}
	start := time.Now()
	deadline := start.Add(wait)
	delay := 200 * time.Millisecond
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, time.Since(start), nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, time.Since(start), fmt.Errorf("lock %s: %w", path, err)
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, time.Since(start), fmt.Errorf("the lock %s stayed busy for %s: another heavy run holds it; try again later", path, wait.Round(time.Second))
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, time.Since(start), ctx.Err()
		case <-time.After(delay):
		}
		if delay < 2*time.Second {
			delay *= 2
		}
	}
}

func unwrapPath(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// failure matches lines that usually say what broke: Go's test and vet output, compilers,
// linters, pytest, npm and make.
var failure = regexp.MustCompile(`(?i)(^--- FAIL|^FAIL\b|^panic:|\bERROR\b|\berror:|\berror\[|^E\s{2,}|\bFAILED\b|\bfailed\b|^\S+\.(go|py|ts|js|rs|c|php|yml|yaml):\d+(:\d+)?:|Traceback \(most recent call last\)|\bnpm ERR!|make: \*\*\*|\bfatal:|\bTimeout\b|timed out)`)

// collect reads the combined output line by line: the last lines, and the failure-looking
// lines before them (the first maxMatches).
func collect(r io.Reader, res *Result) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	ring := make([]string, tailLines)
	n := 0
	var matches []string
	var matchAt []int
	for sc.Scan() {
		line := text.Cut(strings.TrimRight(text.StripANSI(sc.Text()), " \t"), lineBytes)
		ring[n%tailLines] = line
		if len(matches) < maxMatches && failure.MatchString(line) {
			matches = append(matches, line)
			matchAt = append(matchAt, n)
		}
		n++
	}
	if sc.Err() != nil {
		// A line past the scanner's buffer: read on without it.
		_, _ = io.Copy(io.Discard, r)
	}
	res.TotalLines = n
	first := n - tailLines
	if first < 0 {
		first = 0
	}
	for i := first; i < n; i++ {
		res.Tail = append(res.Tail, ring[i%tailLines])
	}
	for i, m := range matches {
		if matchAt[i] < first {
			res.Matches = append(res.Matches, m)
		}
	}
}

// Format writes the result as the tool's text.
func (res *Result) Format(w *text.Builder) {
	status := fmt.Sprintf("exit %d", res.ExitCode)
	if res.TimedOut {
		status += " (timed out, process group killed)"
	}
	if res.Err != nil {
		status += fmt.Sprintf(" (%v)", res.Err)
	}
	w.Printf("%s in %s; %s\n", status, res.Duration.Round(100*time.Millisecond), res.LockNote)
	w.Printf("output: %d lines", res.TotalLines)
	if res.TotalLines > len(res.Tail) {
		w.Printf(", the last %d shown", len(res.Tail))
	}
	w.WriteString("\n")
	body := text.NewBuilder(outputBytes)
	if len(res.Matches) > 0 {
		body.Printf("lines that look like failures, before the tail (%d", len(res.Matches))
		if len(res.Matches) == maxMatches {
			body.WriteString(", the first ones only")
		}
		body.WriteString("):\n")
		for _, m := range res.Matches {
			body.WriteString(m + "\n")
		}
		body.WriteString("---\n")
	}
	for _, l := range res.Tail {
		body.WriteString(l + "\n")
	}
	if res.TotalLines > 0 {
		w.WriteString("```\n" + strings.TrimSuffix(body.String(), "\n") + "\n```\n")
	}
}
