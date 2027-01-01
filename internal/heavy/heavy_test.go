// SPDX-License-Identifier: GPL-3.0-or-later

package heavy

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"git.ciepiela.org/dawid/agent-mcp/internal/text"
)

func TestRunWithoutLock(t *testing.T) {
	dir := t.TempDir()
	res, err := Run(context.Background(), Request{
		Command: `sh -c 'for i in $(seq 1 200); do echo "line $i"; done; echo "--- FAIL: TestX" ; echo done; exit 3'`,
		Cwd:     dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || res.TotalLines != 202 || len(res.Tail) != tailLines {
		t.Errorf("exit=%d lines=%d tail=%d", res.ExitCode, res.TotalLines, len(res.Tail))
	}
	if !strings.Contains(res.LockNote, "no lock") {
		t.Errorf("note = %q", res.LockNote)
	}
	w := text.NewBuilder(32 << 10)
	res.Format(w)
	out := w.String()
	for _, want := range []string{"exit 3 in", "output: 202 lines, the last 60 shown", "--- FAIL: TestX", "line 200"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "line 100\n") {
		t.Error("a line before the tail that is no failure is shown")
	}
}

func TestRunFailureLinesBeforeTail(t *testing.T) {
	res, err := Run(context.Background(), Request{
		Argv: []string{"sh", "-c", `echo "main.go:3:1: undefined: x"; for i in $(seq 1 100); do echo ok $i; done`},
		Cwd:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Matches) != 1 || res.Matches[0] != "main.go:3:1: undefined: x" {
		t.Errorf("matches = %q", res.Matches)
	}
}

func TestRunLockWaitsAndTimesOut(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "heavy.lock")
	f, err := os.Create(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	// Busy: gives up after the wait.
	_, err = Run(context.Background(), Request{Argv: []string{"true"}, Cwd: t.TempDir(), Lock: lock, Wait: 300 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "stayed busy") {
		t.Fatalf("err = %v", err)
	}
	// Released while waiting: runs, and says it waited.
	go func() { time.Sleep(500 * time.Millisecond); _ = f.Close() }()
	res, err := Run(context.Background(), Request{Argv: []string{"echo", "hi"}, Cwd: t.TempDir(), Lock: lock, Wait: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.Waited < 400*time.Millisecond || res.ExitCode != 0 || res.Tail[0] != "hi" {
		t.Errorf("waited=%s exit=%d tail=%q", res.Waited, res.ExitCode, res.Tail)
	}
	// The lock is free again afterwards.
	g, _ := os.Open(lock)
	defer func() { _ = g.Close() }()
	if err := syscall.Flock(int(g.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lock is still held: %v", err)
	}
}

func TestRunTimeoutKillsGroup(t *testing.T) {
	start := time.Now()
	res, err := Run(context.Background(), Request{
		Argv:    []string{"sh", "-c", "sleep 30 & sleep 30; echo never"},
		Cwd:     t.TempDir(),
		Timeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.ExitCode == 0 || time.Since(start) > 15*time.Second {
		t.Errorf("timedOut=%v exit=%d after %s", res.TimedOut, res.ExitCode, time.Since(start))
	}
}

func TestRunRefuses(t *testing.T) {
	dir := t.TempDir()
	for name, r := range map[string]Request{
		"nothing":       {Cwd: dir},
		"both":          {Argv: []string{"true"}, Command: "true", Cwd: dir},
		"relative cwd":  {Argv: []string{"true"}, Cwd: "."},
		"missing cwd":   {Argv: []string{"true"}, Cwd: filepath.Join(dir, "nope")},
		"shell op":      {Command: "echo a | cat", Cwd: dir},
		"variable":      {Command: "echo $HOME", Cwd: dir},
		"shell on argv": {Argv: []string{"true"}, Shell: true, Cwd: dir},
		"unclosed":      {Command: `echo "a`, Cwd: dir},
		"no such":       {Argv: []string{"/nonexistent/binary"}, Cwd: dir},
	} {
		if _, err := Run(context.Background(), r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	res, err := Run(context.Background(), Request{Command: "echo a | cat", Shell: true, Cwd: dir})
	if err != nil || res.Tail[0] != "a" {
		t.Errorf("shell=true: res=%+v err=%v", res, err)
	}
}

func TestSplit(t *testing.T) {
	for in, want := range map[string]string{
		`go test ./... -run 'TestA|TestB'`: `go|test|./...|-run|TestA|TestB`,
		`echo "a \"b\"" c\ d ''`:           `echo|a "b"|c d|`,
		`make -C dir~x`:                    `make|-C|dir~x`,
		`grep "a\.b\$" x`:                  `grep|a\.b$|x`,
	} {
		got, err := Split(in)
		if err != nil || strings.Join(got, "|") != want {
			t.Errorf("Split(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"a > b", "a && b", "~/x", "a *.go", "`id`"} {
		if _, err := Split(in); err == nil {
			t.Errorf("Split(%q) accepted", in)
		}
	}
}

func TestRunStopsLeftovers(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	// The command exits at once and leaves a child behind that ignores SIGTERM.
	res, err := Run(context.Background(), Request{
		Argv: []string{"sh", "-c", `(trap "" TERM; exec sleep 60) >/dev/null 2>&1 & echo $! > ` + pidFile},
		Cwd:  dir,
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	data, _ := os.ReadFile(pidFile)
	pid := 0
	for _, c := range strings.TrimSpace(string(data)) {
		pid = pid*10 + int(c-'0')
	}
	if pid == 0 || running(pid) {
		t.Errorf("the left child %d still runs", pid)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// running tells whether pid is alive, polling briefly. A zombie counts as stopped: in a
// container whose PID 1 does not reap (as CI's), the killed orphan stays one, and
// kill(pid, 0) still succeeds on it.
func running(pid int) bool {
	for i := 0; i < 20; i++ {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		// The state follows the command's closing parenthesis: "pid (comm) S ...".
		if rest := stat[bytes.LastIndexByte(stat, ')')+1:]; len(rest) > 1 && rest[1] == 'Z' {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
	return true
}

func TestEnvironDropsTokens(t *testing.T) {
	t.Setenv("FORGEJO_TOKEN", "x")
	t.Setenv("MULTICA_TOKEN", "y")
	t.Setenv("AGENT_MCP_KEPT", "z")
	kept := false
	for _, kv := range Environ() {
		if strings.HasPrefix(kv, "FORGEJO_TOKEN=") || strings.HasPrefix(kv, "MULTICA_TOKEN=") {
			t.Errorf("%s is passed on", strings.SplitN(kv, "=", 2)[0])
		}
		kept = kept || kv == "AGENT_MCP_KEPT=z"
	}
	if !kept {
		t.Error("another variable is dropped")
	}
}

func TestLockIsNoFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "lock")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	_, err := Run(context.Background(), Request{Argv: []string{"true"}, Cwd: t.TempDir(), Lock: fifo, Wait: time.Second})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("err = %v", err)
	}
}
