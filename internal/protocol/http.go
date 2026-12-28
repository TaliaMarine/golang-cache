package protocol

// This file defines the HTTP wire contract between `golang-cache proxy`
// (which holds real S3 credentials and talks to the object store) and
// `golang-cache client` (a thin GOCACHEPROG-speaking shim with no S3
// credentials that forwards over this HTTP API, from e.g. inside a
// Dockerfile RUN stage reaching the proxy over the pod network).
//
// It intentionally mirrors the same get/put semantics as the stdio
// protocol but carries raw, uncompressed object bytes: compression is an
// implementation detail of the proxy's S3 backend, and recompressing on
// every localhost/pod-network hop would only burn CPU for no bandwidth
// benefit.

import "net/url"

// ObjectsPath returns the path (relative to the proxy's base URL) for the
// object identified by actionID (already hex-encoded).
func ObjectsPath(actionIDHex string) string {
	return "/v1/objects/" + url.PathEscape(actionIDHex)
}

// MetricsPath is served only by `golang-cache proxy`.
const MetricsPath = "/metrics"

// HealthPath is served only by `golang-cache proxy`.
const HealthPath = "/healthz"

// HTTP headers used on the GET response (a cache hit) and the PUT request.
const (
	// HeaderOutputID carries the hex-encoded OutputID.
	HeaderOutputID = "X-Golang-Cache-Output-Id"
	// HeaderSize carries the decimal size, in bytes, of the (uncompressed)
	// object body. On a GET response this is redundant with
	// Content-Length but kept for symmetry/clarity; on a PUT request the
	// client sets Content-Length and this header is not required.
	HeaderSize = "X-Golang-Cache-Size"
)

// OutputIDQueryParam is the PUT request query parameter carrying the
// hex-encoded OutputID to store alongside the body.
const OutputIDQueryParam = "outputID"
