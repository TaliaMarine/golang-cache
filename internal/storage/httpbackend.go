package storage

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/TaliaMarine/golang-cache/internal/breaker"
	"github.com/TaliaMarine/golang-cache/internal/protocol"
)

// HTTPBackend implements Backend by forwarding get/put calls over HTTP to
// a `golang-cache proxy` instance. It's used by `golang-cache client`,
// which speaks the GOCACHEPROG stdio protocol but holds no S3 credentials
// of its own.
//
// Like S3Backend, it has its own circuit breaker and per-call timeouts so
// an unreachable proxy can't stall a build either.
type HTTPBackend struct {
	baseURL string
	client  *http.Client
	log     *slog.Logger

	getTimeout time.Duration
	putTimeout time.Duration

	breaker *breaker.Breaker
}

// HTTPConfig configures HTTPBackend.
type HTTPConfig struct {
	BaseURL                 string
	GetTimeout              time.Duration
	PutTimeout              time.Duration
	CircuitBreakerMaxErrors int
	CircuitBreakerCooldown  time.Duration
}

// NewHTTPBackend builds an HTTPBackend targeting cfg.BaseURL (e.g.
// "http://127.0.0.1:8080").
func NewHTTPBackend(cfg HTTPConfig, log *slog.Logger) *HTTPBackend {
	if log == nil {
		log = slog.Default()
	}
	return &HTTPBackend{
		baseURL:    cfg.BaseURL,
		client:     &http.Client{},
		log:        log,
		getTimeout: cfg.GetTimeout,
		putTimeout: cfg.PutTimeout,
		breaker:    breaker.New(cfg.CircuitBreakerMaxErrors, cfg.CircuitBreakerCooldown),
	}
}

func (h *HTTPBackend) Get(ctx context.Context, actionID []byte) ([]byte, io.ReadCloser, int64, error) {
	if !h.breaker.Allow() {
		return nil, nil, 0, ErrNotFound
	}

	// Note: cancel is deliberately NOT deferred here. On the success path
	// it's handed to cancelOnClose so the request's context stays alive
	// for as long as the caller is still reading the response body; on
	// every error path below we cancel it explicitly before returning.
	getCtx, cancel := context.WithTimeout(ctx, h.getTimeout)

	u := h.baseURL + protocol.ObjectsPath(hex.EncodeToString(actionID))
	req, err := http.NewRequestWithContext(getCtx, http.MethodGet, u, nil)
	if err != nil {
		cancel()
		h.recordFailure(err)
		return nil, nil, 0, ErrNotFound
	}

	resp, err := h.client.Do(req)
	if err != nil {
		cancel()
		h.recordFailure(err)
		return nil, nil, 0, ErrNotFound
	}

	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		cancel()
		h.breaker.RecordSuccess()
		return nil, nil, 0, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		h.recordFailure(fmt.Errorf("proxy returned status %d", resp.StatusCode))
		return nil, nil, 0, ErrNotFound
	}

	outputID, err := hex.DecodeString(resp.Header.Get(protocol.HeaderOutputID))
	if err != nil {
		resp.Body.Close()
		cancel()
		h.recordFailure(err)
		return nil, nil, 0, ErrNotFound
	}
	size, _ := strconv.ParseInt(resp.Header.Get(protocol.HeaderSize), 10, 64)

	h.breaker.RecordSuccess()
	return outputID, &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}, size, nil
}

func (h *HTTPBackend) Put(ctx context.Context, actionID, outputID []byte, body io.Reader, size int64) error {
	if !h.breaker.Allow() {
		h.log.Warn("circuit breaker open: dropping put", "action_id", hex.EncodeToString(actionID))
		return nil
	}

	putCtx, cancel := context.WithTimeout(ctx, h.putTimeout)
	defer cancel()

	q := url.Values{}
	q.Set(protocol.OutputIDQueryParam, hex.EncodeToString(outputID))
	u := h.baseURL + protocol.ObjectsPath(hex.EncodeToString(actionID)) + "?" + q.Encode()

	req, err := http.NewRequestWithContext(putCtx, http.MethodPut, u, body)
	if err != nil {
		h.recordFailure(err)
		return nil
	}
	req.ContentLength = size

	resp, err := h.client.Do(req)
	if err != nil {
		h.recordFailure(err)
		return nil
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)

	if resp.StatusCode != http.StatusNoContent {
		h.recordFailure(fmt.Errorf("proxy returned status %d", resp.StatusCode))
		return nil
	}
	h.breaker.RecordSuccess()
	return nil
}

func (h *HTTPBackend) recordFailure(err error) {
	wasTripped := h.breaker.Tripped()
	h.breaker.RecordFailure()
	if !wasTripped && h.breaker.Tripped() {
		h.log.Error("circuit breaker tripped open (proxy unreachable)")
	}
	h.log.Warn("proxy call failed", "err", err)
}

// cancelOnClose calls cancel when the wrapped ReadCloser is closed,
// releasing the context.WithTimeout created for the HTTP round trip only
// once the caller is done reading the body.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	defer c.cancel()
	return c.ReadCloser.Close()
}
