package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/TaliaMarine/golang-cache/internal/cacheproc"
	"github.com/TaliaMarine/golang-cache/internal/config"
	"github.com/TaliaMarine/golang-cache/internal/protocol"
	"github.com/TaliaMarine/golang-cache/internal/storage"
)

// runClient implements `golang-cache client`: a GOCACHEPROG stdio child
// that forwards get/put calls over HTTP to a `golang-cache proxy`
// instance, rather than talking to S3 directly. This is what gets pointed
// at by GOCACHEPROG from inside e.g. a Dockerfile RUN stage, which
// shouldn't need S3 credentials of its own; the real proxy process (with
// real credentials) runs elsewhere reachable over the pod network.
func runClient(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	proxyURL := fs.String("proxy-url", "", "base URL of the golang-cache proxy (overrides GCACHE_PROXY_URL)")
	fs.Parse(args)

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if *proxyURL != "" {
		cfg.ProxyURL = *proxyURL
	}
	log := cfg.Logger()

	backend := storage.NewHTTPBackend(storage.HTTPConfig{
		BaseURL:                 cfg.ProxyURL,
		GetTimeout:              cfg.GetTimeout,
		PutTimeout:              cfg.PutTimeout,
		CircuitBreakerMaxErrors: cfg.CircuitBreakerMaxErrors,
	}, log)

	conn := protocol.NewStdioConn(os.Stdin, os.Stdout)
	h, cleanup, err := cacheproc.New(conn, backend, log, "")
	if err != nil {
		return err
	}
	defer cleanup()

	log.Info("golang-cache client starting", "version", version, "proxy_url", cfg.ProxyURL)
	return h.Run(ctx)
}
