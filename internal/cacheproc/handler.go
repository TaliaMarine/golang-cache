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

	"github.com/TaliaMarine/golang-cache/internal/protocol"
	"github.com/TaliaMarine/golang-cache/internal/storage"
)

// Handler serves the GOCACHEPROG protocol over a protocol.StdioConn,
// backed by a storage.Backend. One Handler is used for the lifetime of a
// single `go` invocation (one process, created fresh per CI job for
// `direct` mode, or per Dockerfile RUN stage for `client` mode).
type Handler struct {
	conn    *protocol.StdioConn
	backend storage.Backend
	log     *slog.Logger

	cacheDir string // local scratch dir for materialized get/put files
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
func (h *Handler) Run(ctx context.Context) error {
	if err := h.conn.WriteResponse(&protocol.Response{
		ID:            0,
		KnownCommands: []protocol.Cmd{protocol.CmdGet, protocol.CmdPut, protocol.CmdClose},
	}); err != nil {
		return fmt.Errorf("writing capability handshake: %w", err)
	}

	for {
		req, err := h.conn.ReadRequest()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("reading request: %w", err)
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

func (h *Handler) handleGet(ctx context.Context, req *protocol.Request) {
	outputID, body, size, err := h.backend.Get(ctx, req.ActionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
			return
		}
		h.log.Error("get failed", "err", err)
		h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
		return
	}
	defer body.Close()

	path := filepath.Join(h.cacheDir, fmt.Sprintf("o-%x", req.ActionID))
	f, err := os.Create(path)
	if err != nil {
		h.log.Error("failed to create local cache file", "err", err)
		h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
		return
	}
	n, err := io.Copy(f, body)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		h.log.Error("failed to materialize get hit to disk", "err", errors.Join(err, closeErr))
		os.Remove(path)
		h.conn.WriteResponse(&protocol.Response{ID: req.ID, Miss: true})
		return
	}
	if size == 0 {
		size = n
	}

	h.conn.WriteResponse(&protocol.Response{
		ID:       req.ID,
		OutputID: outputID,
		Size:     size,
		DiskPath: path,
	})
}

func (h *Handler) handlePut(ctx context.Context, req *protocol.Request) {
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
		h.log.Error("put to backend failed", "err", err)
	}

	h.conn.WriteResponse(&protocol.Response{ID: req.ID, DiskPath: path})
}
