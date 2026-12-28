// Package storage defines the cache storage backend abstraction and the S3
// implementation used in production.
package storage

import (
	"context"
	"errors"
	"io"
)

// ErrNotFound is returned by Backend.Get when no object is stored for the
// given ActionID.
var ErrNotFound = errors.New("storage: object not found")

// Backend is the storage abstraction golang-cache's protocol handlers talk
// to. Implementations are responsible for their own transparent compression,
// TTL/refresh-on-hit behavior and reliability (circuit breaking, timeouts);
// callers only see a plain get/put interface that can fail or miss.
type Backend interface {
	// Get retrieves the object stored for actionID. On a cache miss it
	// returns ErrNotFound. The caller owns body and must Close it.
	Get(ctx context.Context, actionID []byte) (outputID []byte, body io.ReadCloser, size int64, err error)

	// Put stores body (exactly size bytes) under actionID, recording
	// outputID alongside it for later retrieval via Get.
	Put(ctx context.Context, actionID, outputID []byte, body io.Reader, size int64) error
}
