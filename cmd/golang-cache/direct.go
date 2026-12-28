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

// runDirect implements `golang-cache direct`: a GOCACHEPROG stdio child
// that talks to S3 directly. One process per ephemeral CI job; no
// persistent local state to manage since the pod dies after the job, so
// its scratch cache dir is just an os.MkdirTemp cleaned up on exit.
func runDirect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("direct", flag.ExitOnError)
	fs.Parse(args)

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := cfg.RequireS3Bucket(); err != nil {
		return err
	}
	log := cfg.Logger()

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
	}, log, nil)
	if err != nil {
		return fmt.Errorf("building S3 backend: %w", err)
	}

	conn := protocol.NewStdioConn(os.Stdin, os.Stdout)
	h, cleanup, err := cacheproc.New(conn, backend, log, "")
	if err != nil {
		return err
	}
	defer cleanup()

	log.Info("golang-cache direct starting", "version", version, "bucket", cfg.S3Bucket, "ttl", cfg.TTL)
	return h.Run(ctx)
}
