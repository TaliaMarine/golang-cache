package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"

	"github.com/TaliaMarine/golang-cache/internal/config"
	"github.com/TaliaMarine/golang-cache/internal/metrics"
	"github.com/TaliaMarine/golang-cache/internal/proxysrv"
	"github.com/TaliaMarine/golang-cache/internal/storage"
)

// runProxy implements `golang-cache proxy`: a small long-running HTTP
// server exposing get/put semantics over HTTP (instead of GOCACHEPROG's
// stdio) so sibling processes (e.g. a Docker buildx build stage) can
// share one cache connection without holding S3 credentials themselves.
// It's also the only mode that exposes /metrics, since direct/client
// processes are too short-lived for that to be worth it.
func runProxy(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("proxy", flag.ExitOnError)
	listenAddr := fs.String("listen", "", "address to listen on (overrides GCACHE_PROXY_LISTEN_ADDR)")
	fs.Parse(args)

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := cfg.RequireS3Bucket(); err != nil {
		return err
	}
	if *listenAddr != "" {
		cfg.ProxyListenAddr = *listenAddr
	}
	log := cfg.Logger()

	counters := metrics.New()

	backend, err := storage.NewS3Backend(ctx, storage.S3Config{
		Endpoint:                cfg.S3Endpoint,
		Bucket:                  cfg.S3Bucket,
		Region:                  cfg.S3Region,
		ForcePathStyle:          cfg.S3ForcePathStyle,
		AccessKeyID:             cfg.S3AccessKeyID,
		SecretAccessKey:         cfg.S3SecretAccessKey,
		TTL:                     cfg.TTL,
		TTLRefreshThreshold:     cfg.TTLRefreshThreshold,
		GetTimeout:              cfg.GetTimeout,
		PutTimeout:              cfg.PutTimeout,
		CircuitBreakerMaxErrors: cfg.CircuitBreakerMaxErrors,
	}, log, counters)
	if err != nil {
		return fmt.Errorf("building S3 backend: %w", err)
	}

	srv := proxysrv.New(backend, log, counters.Handler())
	httpSrv := &http.Server{
		Addr:    cfg.ProxyListenAddr,
		Handler: srv,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("golang-cache proxy listening", "version", version, "addr", cfg.ProxyListenAddr, "bucket", cfg.S3Bucket)
		errCh <- httpSrv.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		log.Info("golang-cache proxy shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.PutTimeout+cfg.GetTimeout)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
