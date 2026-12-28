// Package cacheproc drives the GOCACHEPROG stdio protocol (internal/protocol)
// against a storage.Backend, materializing get hits and puts as files on
// local disk the way the go command's cache driver requires (it reads
// cached content itself, from a DiskPath, not from the JSON response).
//
// This is shared between `golang-cache direct` (backend = S3) and
// `golang-cache client` (backend = HTTP forward to a `golang-cache proxy`):
// both are, from the go command's point of view, an ordinary GOCACHEPROG
// child, and only differ in which storage.Backend they're constructed with.
package cacheproc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/TaliaMarine/golang-cache/internal/protocol"
	"github.com/TaliaMarine/golang-cache/internal/storage"
)

// heartbeatInterval is how often Run logs a progress summary while a build
// is in flight, so a quiet stretch (the go command waiting on a slow
// get/put, or just not asking for anything) is visibly "still running",
// not indistinguishable from stuck.
const heartbeatInterval = 15 * time.Second

// Handler serves the GOCACHEPROG protocol over a protocol.StdioConn,
// backed by a storage.Backend. One Handler is used for the lifetime of a
// single `go` invocation (one process, created fresh per CI job for
// `direct` mode, or per Dockerfile RUN stage for `client` mode).
type Handler struct {
	conn    *protocol.StdioConn
	backend storage.Backend
	log     *slog.Logger

	cacheDir string // local scratch dir for materialized get/put files

	// Counters are updated from the single request-processing goroutine in
	// Run's loop but read concurrently by the heartbeat goroutine, hence
	// atomics rather than plain ints.
	gets, hits, misses, puts atomic.Int64
	bytesIn, bytesOut        atomic.Int64
}

// New builds a Handler. cacheDir is used to materialize cache hits and
// puts as local files (required by the GOCACHEPROG protocol: the go
// command reads cache content from disk, not from the JSON response). If
// cacheDir is empty, a process-lifetime temp dir is created and removed
// when Close is called.
func New(conn *protocol.StdioConn, backend storage.Backend, log *slog.Logger, cacheDir string) (*Handler, func(), error) {
	cleanup := func() {}
	if cacheDir == "" {
		dir, err := os.MkdirTemp("", "golang-cache-*")
		if err != nil {
			return nil, nil, fmt.Errorf("creating cache scratch dir: %w", err)
		}
		cacheDir = dir
		cleanup = func() { os.RemoveAll(dir) }
	}
	if log == nil {
		log = slog.Default()
	}
	return &Handler{conn: conn, backend: backend, log: log, cacheDir: cacheDir}, cleanup, nil
}

// Run announces capabilities and then serves requests until a "close"
// request is handled or the connection is closed (EOF).
func (h *Handler) Run(ctx context.Context) (err error) {
	start := time.Now()
	if err := h.conn.WriteResponse(&protocol.Response{
		ID:            0,
		KnownCommands: []protocol.Cmd{protocol.CmdGet, protocol.CmdPut, protocol.CmdClose},
	}); err != nil {
		return fmt.Errorf("writing capability handshake: %w", err)
	}
	h.log.Info("golang-cache ready, serving GOCACHEPROG requests")

	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	defer stopHeartbeat()
	go h.runHeartbeat(heartbeatCtx)

	defer func() {
		h.log.Info("golang-cache finished",
			"duration", time.Since(start).Round(time.Millisecond),
			"gets", h.gets.Load(), "hits", h.hits.Load(), "misses", h.misses.Load(),
			"puts", h.puts.Load(), "bytes_in", h.bytesIn.Load(), "bytes_out", h.bytesOut.Load(),
			"err", err,
		)
	}()

	for {
		req, reqErr := h.conn.ReadRequest()
		if reqErr != nil {
			if errors.Is(reqErr, io.EOF) {
				return nil
			}
			return fmt.Errorf("reading request: %w", reqErr)
		}

		switch req.Command {
		case protocol.CmdGet:
			h.handleGet(ctx, req)
		case protocol.CmdPut:
			h.handlePut(ctx, req)
		case protocol.CmdClose:
			h.conn.WriteResponse(&protocol.Response{ID: req.ID})
			return nil
		default:
			h.conn.WriteResponse(&protocol.Response{
				ID:  req.ID,
				Err: fmt.Sprintf("unsupported command %q", req.Command),
			})
		}
	}
}

// runHeartbeat periodically logs cumulative request counts while Run's
// loop is blocked waiting on the go command, so a long quiet stretch reads
// as "still running, nothing requested" rather than looking hung.
func (h *Handler) runHeartbeat(ctx context.Context) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.log.Info("golang-cache still running",
				"gets", h.gets.Load(), "hits", h.hits.Load(), "misses", h.misses.Load(),
				"puts", h.puts.Load(), "bytes_in", h.bytesIn.Load(), "bytes_out", h.bytesOut.Load(),
			)
		}
	}
}

// shortHex renders enough of an ActionID to correlate log lines without
// printing the full 32-byte hash.
func shortHex(b []byte) string {
	if len(b) > 8 {
		b = b[:8]
	}
	return fmt.Sprintf("%x", b)
}

func (h *Handler) handleGet(ctx context.Context, req *protocol.Request) {
	start := time.Now()
	h.gets.Add(1)
	actionID := shortHex(req.ActionID)

	outputID, body, size, err := h.backend.Get(ctx, req.ActionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			h.misses.Add(1)
			h.log.Debug("cache miss", "action_id", actionID, "duration", time.Since(start).Round(time.Millisecond))
			h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
			return
		}
		h.misses.Add(1)
		h.log.Error("get failed", "action_id", actionID, "err", err)
		h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
		return
	}
	defer body.Close()

	path := filepath.Join(h.cacheDir, fmt.Sprintf("o-%x", req.ActionID))
	f, err := os.Create(path)
	if err != nil {
		h.misses.Add(1)
		h.log.Error("failed to create local cache file", "action_id", actionID, "err", err)
		h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
		return
	}
	n, err := io.Copy(f, body)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		h.misses.Add(1)
		h.log.Error("failed to materialize get hit to disk", "action_id", actionID, "err", errors.Join(err, closeErr))
		os.Remove(path)
		h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
		return
	}
	if size == 0 {
		size = n
	}
	h.hits.Add(1)
	h.bytesIn.Add(size)
	h.log.Debug("cache hit", "action_id", actionID, "size", size, "duration", time.Since(start).Round(time.Millisecond))

	h.conn.WriteResponse(&protocol.Response{
		ID:       req.ID,
		OutputID: outputID,
		Size:     size,
		DiskPath: path,
	})
}

func (h *Handler) handlePut(ctx context.Context, req *protocol.Request) {
	start := time.Now()
	h.puts.Add(1)
	actionID := shortHex(req.ActionID)

	var body []byte
	if req.BodySize > 0 {
		b, err := h.conn.ReadBody()
		if err != nil {
			h.conn.WriteResponse(&protocol.Response{ID: req.ID, Err: err.Error()})
			return
		}
		body = b
	}

	path := filepath.Join(h.cacheDir, fmt.Sprintf("o-%x", req.ActionID))
	if err := os.WriteFile(path, body, 0o600); err != nil {
		h.conn.WriteResponse(&protocol.Response{ID: req.ID, Err: err.Error()})
		return
	}

	if err := h.backend.Put(ctx, req.ActionID, req.OutputID, bytes.NewReader(body), int64(len(body))); err != nil {
		// Backends are expected to swallow their own transient errors
		// (that's the whole point of the circuit breaker) but if one
		// still bubbles up here, don't fail the build over a cache
		// write: log and report success anyway.
		h.log.Error("put to backend failed", "action_id", actionID, "err", err)
	}
	h.bytesOut.Add(int64(len(body)))
	h.log.Debug("cache put", "action_id", actionID, "size", len(body), "duration", time.Since(start).Round(time.Millisecond))

	h.conn.WriteResponse(&protocol.Response{ID: req.ID, DiskPath: path})
}
