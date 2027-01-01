// SPDX-License-Identifier: GPL-3.0-or-later

// Command agent-mcp is an MCP server on stdio that gives coding agents compact answers:
// knowledge passages, CI failures, pull request and board state, and heavy runs under a lock.
//
//	agent-mcp          serve MCP on stdin/stdout (what an MCP client starts)
//	agent-mcp config   print the resolved settings (the token only as set or not)
//	agent-mcp version  print the version
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"git.ciepiela.org/dawid/agent-mcp/internal/config"
	"git.ciepiela.org/dawid/agent-mcp/internal/server"
)

// version is set by the release build (-X main.version=…).
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "version", "--version", "-v":
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	case "help", "--help", "-h":
		_, _ = fmt.Fprintln(stdout, "usage: agent-mcp [serve|config|version]\n\nServes MCP on stdin/stdout; see the README for the settings.")
		return 0
	case "config", "serve":
	default:
		_, _ = fmt.Fprintf(stderr, "agent-mcp: unknown command %q (serve, config, version)\n", cmd)
		return 2
	}
	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "agent-mcp:", err)
		return 1
	}
	if cmd == "config" {
		_, _ = fmt.Fprint(stdout, cfg.Describe())
		return 0
	}
	// Logs go to stderr: stdout carries the protocol.
	log.SetOutput(stderr)
	log.SetFlags(0)
	log.SetPrefix("agent-mcp: ")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := server.New(version, server.FromConfig(cfg))
	if err := s.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		log.Print(err)
		return 1
	}
	return 0
}
