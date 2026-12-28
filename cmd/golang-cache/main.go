// Command golang-cache implements an S3-backed GOCACHEPROG cache, with
// three subcommands: direct (talks to S3 directly over the GOCACHEPROG
// stdio protocol), proxy (a long-running HTTP front for a shared S3
// connection) and client (a GOCACHEPROG stdio shim that forwards to a
// running proxy). See the README for usage of each.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

// version is overridden at build time via -ldflags "-X main.version=...";
// see the release workflow and Dockerfile.
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "golang-cache:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		printUsage()
		return fmt.Errorf("missing subcommand")
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	switch args[0] {
	case "direct":
		return runDirect(ctx, args[1:])
	case "proxy":
		return runProxy(ctx, args[1:])
	case "client":
		return runClient(ctx, args[1:])
	case "-h", "--help", "help":
		printUsage()
		return nil
	case "-v", "--version", "version":
		fmt.Println("golang-cache", version)
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown subcommand %q; want one of: direct, proxy, client", args[0])
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `usage: golang-cache <direct|proxy|client> [flags]

  direct   GOCACHEPROG stdio child talking to S3 directly. Point
           GOCACHEPROG at this inside a CI job.
  proxy    Long-running HTTP server fronting S3, for sharing one cache
           connection across sibling processes (e.g. a buildx build).
  client   GOCACHEPROG stdio child that forwards to a running "proxy"
           over HTTP. Point GOCACHEPROG at this from inside a container
           that shouldn't hold S3 credentials directly.

See the README for configuration (GCACHE_* environment variables) and
concrete usage examples for each mode.`)
}
