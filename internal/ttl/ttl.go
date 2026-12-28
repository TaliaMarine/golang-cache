// Package ttl implements the pure decision logic behind golang-cache's
// sliding-TTL / refresh-on-hit behavior. It intentionally has no
// dependency on the storage backend or any wall clock: callers pass in
// "now" explicitly, which both keeps this package trivially unit-testable
// and makes the actual S3 refresh call (internal/storage) easy to keep
// asynchronous and non-blocking.
package ttl

import "time"

// Default is the default cache object lifetime applied on Put and used as
// the refresh target on a near-expiry Get hit, if GCACHE_TTL isn't set.
const Default = 7 * 24 * time.Hour

// DefaultRefreshThreshold is the default fraction of the TTL window: once
// less than this fraction of the window remains before expiry, a hit
// triggers a refresh. If GCACHE_TTL_REFRESH_THRESHOLD isn't set.
const DefaultRefreshThreshold = 0.5

// NewExpiry returns the Expires value to set on Put (or on a refresh),
// given the current time and the configured TTL.
func NewExpiry(now time.Time, ttl time.Duration) time.Time {
	return now.Add(ttl)
}

// ShouldRefresh reports whether an object whose Expires metadata is set to
// expires should have its expiry refreshed, given the current time, the
// configured TTL window and refresh threshold (a fraction in [0,1] of ttl).
//
// An object with a zero/unset Expires is treated as needing a refresh,
// since that means no sliding-TTL metadata was ever recorded for it (e.g.
// it predates this feature, or was written by a bucket without a lifecycle
// rule yet) and setting one now is strictly safer than leaving it unset.
//
// An object that has already expired (expires is in the past) is NOT
// refreshed: it's a race against the bucket lifecycle rule we've already
// lost, and the data may be gone or about to be gone regardless of what we
// write; treat it like any other near-miss and let the next Put repopulate
// it cleanly.
func ShouldRefresh(now, expires time.Time, ttlWindow time.Duration, threshold float64) bool {
	if expires.IsZero() {
		return true
	}
	remaining := expires.Sub(now)
	if remaining <= 0 {
		return false
	}
	thresholdDuration := time.Duration(float64(ttlWindow) * threshold)
	return remaining < thresholdDuration
}
