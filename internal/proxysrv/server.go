// Package proxysrv implements the HTTP server side of `golang-cache
// proxy`: it exposes the real storage.Backend (holding S3 credentials)
// over HTTP so that `golang-cache client` can reach it without those
// credentials ever leaving the proxy process.
package proxysrv

import (
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/TaliaMarine/golang-cache/internal/protocol"
	"github.com/TaliaMarine/golang-cache/internal/storage"
)

// Server serves the golang-cache HTTP object API against backend.
type Server struct {
	backend storage.Backend
	log     *slog.Logger
	mux     *http.ServeMux
}

// New builds a Server. metricsHandler, if non-nil, is mounted at
// protocol.MetricsPath.
func New(backend storage.Backend, log *slog.Logger, metricsHandler http.Handler) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{backend: backend, log: log, mux: http.NewServeMux()}
	s.mux.HandleFunc("/v1/objects/", s.handleObject)
	s.mux.HandleFunc(protocol.HealthPath, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	if metricsHandler != nil {
		s.mux.Handle(protocol.MetricsPath, metricsHandler)
	}
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleObject(w http.ResponseWriter, r *http.Request) {
	actionIDHex := strings.TrimPrefix(r.URL.Path, "/v1/objects/")
	actionID, err := hex.DecodeString(actionIDHex)
	if err != nil || actionIDHex == "" {
		http.Error(w, "invalid action id", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.handleGet(w, r, actionID)
	case http.MethodPut:
		s.handlePut(w, r, actionID)
	default:
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request, actionID []byte) {
	outputID, body, size, err := s.backend.Get(r.Context(), actionID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		s.log.Error("proxy get failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer body.Close()

	w.Header().Set(protocol.HeaderOutputID, hex.EncodeToString(outputID))
	w.Header().Set(protocol.HeaderSize, strconv.FormatInt(size, 10))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, body); err != nil {
		// The go command routinely cancels in-flight Get requests it no
		// longer needs (e.g. when the GOCACHEPROG child process exits at
		// the end of a build, with prefetches still in flight) -- that's
		// normal client-driven teardown, not a server problem, so it's
		// logged quietly rather than at Warn.
		if r.Context().Err() != nil {
			s.log.Debug("proxy get: client went away while streaming body", "err", err)
		} else {
			s.log.Warn("proxy get: error streaming body to client", "err", err)
		}
	}
}

func (s *Server) handlePut(w http.ResponseWriter, r *http.Request, actionID []byte) {
	outputIDHex := r.URL.Query().Get(protocol.OutputIDQueryParam)
	outputID, err := hex.DecodeString(outputIDHex)
	if err != nil || outputIDHex == "" {
		http.Error(w, "invalid or missing outputID", http.StatusBadRequest)
		return
	}
	if r.ContentLength < 0 {
		http.Error(w, "Content-Length is required", http.StatusLengthRequired)
		return
	}

	if err := s.backend.Put(r.Context(), actionID, outputID, r.Body, r.ContentLength); err != nil {
		s.log.Error("proxy put failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
