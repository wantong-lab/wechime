// Command wx-todo-mcp is a standalone Model Context Protocol (MCP) server
// that exposes wx-todo-studio's local todo tools over stdio JSON-RPC 2.0.
//
// It communicates with core-daemon exclusively through the 0600 Unix domain
// socket ($WX_TODO_HOME/core.sock) and never touches WeChat databases or raw
// secrets directly.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"wx-todo-studio/mcp-server/internal/coreclient"
	"wx-todo-studio/mcp-server/internal/mcp"
)

// version is overridable at build time via -ldflags "-X main.version=...".
var version = mcp.DefaultVersion

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("wx-todo-mcp", flag.ContinueOnError)
	flags.SetOutput(stderr)
	socketFlag := flags.String("socket", "", "path to core-daemon Unix domain socket (default: $WX_TODO_SOCKET or $WX_TODO_HOME/core.sock)")
	showVersion := flags.Bool("version", false, "print version and exit")
	flags.Usage = func() {
		fmt.Fprintf(stderr, "wx-todo-mcp %s — MCP stdio server for wx-todo-studio\n\n", version)
		fmt.Fprintf(stderr, "Usage: wx-todo-mcp [options]\n\nOptions:\n")
		flags.PrintDefaults()
		fmt.Fprintf(stderr, "\nEnvironment:\n  WX_TODO_HOME    Base data directory (default: ~/Library/Application Support/wx-todo-studio)\n  WX_TODO_SOCKET  Explicit core.sock path override\n")
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "wx-todo-mcp %s\n", version)
		return 0
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "wx-todo-mcp: unexpected positional arguments: %v\n", flags.Args())
		return 2
	}

	socketPath := *socketFlag
	if socketPath == "" {
		resolved, err := coreclient.ResolveSocketPath()
		if err != nil {
			fmt.Fprintf(stderr, "wx-todo-mcp: %v\n", err)
			return 1
		}
		socketPath = resolved
	}

	logger := log.New(stderr, "wx-todo-mcp: ", log.LstdFlags)
	client := coreclient.New(socketPath)
	defer client.CloseIdleConnections()

	server := mcp.NewServer(client, stdin, stdout, logger, version)
	if err := server.Serve(context.Background()); err != nil {
		fmt.Fprintf(stderr, "wx-todo-mcp: %v\n", err)
		return 1
	}
	return 0
}
