# golang-cache

An S3-backed implementation of Go's [`GOCACHEPROG`](https://go.dev/doc/go1.24#gocacheprog)
protocol (introduced in Go 1.24), built from scratch against the protocol
as documented in `cmd/go/internal/cacheprog` in the Go toolchain source —
not a fork or port of any existing `GOCACHEPROG` implementation.

It lets ephemeral CI build/test pods (and `docker buildx` build stages)
share a single, persistent Go build cache backed by any S3-compatible
object store — primarily [RustFS](https://github.com/rustfs/rustfs), the
production backend and also what CI tests against, and should work
unmodified against AWS S3 or MinIO too.

The headline feature is **sliding-TTL / refresh-on-hit**: a bucket
lifecycle rule can expire objects by days-since-last-modified (cheap,
no extra infrastructure), while golang-cache keeps *actively read*
objects alive indefinitely by bumping their `Expires` metadata (and, via
a same-object `CopyObject`, their last-modified time) whenever they're
read with less than half their TTL window left — all without blocking
the `go build` that triggered the read. Dependencies that stop being used
age out and get deleted on schedule; dependencies still in active use
never do.

## How it fits together

```
 CI job (ephemeral pod)                    Dockerfile buildx stage
 ┌──────────────────────┐                  ┌───────────────────────┐
 │ go build / go test    │                  │ RUN go build ...       │
 │ GOCACHEPROG=           │                  │ GOCACHEPROG=            │
 │  "golang-cache direct" │                  │  "golang-cache client"  │
 └──────────┬────────────┘                  └───────────┬────────────┘
            │ stdio (GOCACHEPROG)                        │ stdio (GOCACHEPROG)
            ▼                                             ▼
   ┌────────────────┐                           ┌──────────────────┐
   │ golang-cache    │                           │ golang-cache      │
   │ direct          │                           │ client             │
   │ (has S3 creds)  │                           │ (no S3 creds)      │
   └────────┬────────┘                           └─────────┬─────────┘
            │ S3 API                                        │ HTTP
            ▼                                                ▼
     ┌─────────────┐                             ┌─────────────────────┐
     │  S3 bucket   │◄────────── S3 API ──────────│  golang-cache proxy  │
     │ (RustFS/...) │                             │  (has S3 creds,      │
     └─────────────┘                             │   same pod/sidecar)   │
                                                   └─────────────────────┘
```

- **`golang-cache direct`** — a `GOCACHEPROG` stdio child that talks to
  S3 directly. One process per CI job; it holds S3 credentials for the
  lifetime of that one job and nothing else.
- **`golang-cache proxy`** — a small long-running HTTP server exposing
  get/put over HTTP instead of stdio, so a sibling process (e.g. a
  `docker buildx` build stage, which shouldn't hold S3 credentials
  directly) can share the same cache connection. This is the only mode
  that serves `/metrics`.
- **`golang-cache client`** — a `GOCACHEPROG` stdio shim with no S3
  credentials of its own. It speaks the same stdio protocol as `direct`
  but forwards every get/put over HTTP to a running `proxy` (typically
  reachable over `localhost` or the pod network, as a sidecar).

All three share the same get/put handling and local-disk materialization
logic (`internal/cacheproc`); they differ only in which
`storage.Backend` they're built with (S3 directly, vs. HTTP-to-proxy).

## Usage

### `direct` mode (plain CI job)

```sh
export GCACHE_S3_ENDPOINT=https://rustfs.example.internal
export GCACHE_S3_BUCKET=go-build-cache
export GCACHE_S3_ACCESS_KEY_ID=...
export GCACHE_S3_SECRET_ACCESS_KEY=...
export GOCACHEPROG="golang-cache direct"

go build ./...
```

### `proxy` + `client` mode (Docker buildx build stage)

Run the proxy once, somewhere reachable from the build (e.g. the same pod
as the buildx builder, or a sidecar container):

```sh
export GCACHE_S3_ENDPOINT=https://rustfs.example.internal
export GCACHE_S3_BUCKET=go-build-cache
export GCACHE_S3_ACCESS_KEY_ID=...
export GCACHE_S3_SECRET_ACCESS_KEY=...
golang-cache proxy &  # listens on :8080 by default
```

Then, inside the `Dockerfile` being built (no S3 credentials needed in
the build context at all — only the proxy's address):

```dockerfile
# golang-cache's statically-built binary, copied in from a prior stage or
# a release asset — see the project README for how to obtain it.
COPY --from=golang-cache-binary /golang-cache /usr/local/bin/golang-cache

ENV GOCACHEPROG="golang-cache client"
ENV GCACHE_PROXY_URL="http://127.0.0.1:8080"
RUN go build ./...
```

(`GCACHE_PROXY_URL` defaults to `http://127.0.0.1:8080` already; it's
shown explicitly above for clarity.)

## Configuration

All configuration is via `GCACHE_`-prefixed environment variables
(deliberately not `GOCACHE_`, to avoid colliding with Go's own `GOCACHE`).

| Variable | Modes | Default | Meaning |
|---|---|---|---|
| `GCACHE_S3_ENDPOINT` | direct, proxy | *(AWS default)* | S3-compatible endpoint URL. Leave unset for real AWS S3. |
| `GCACHE_S3_BUCKET` | direct, proxy | *(required)* | Bucket to store cache objects in. |
| `GCACHE_S3_REGION` | direct, proxy | `us-east-1` | Region. |
| `GCACHE_S3_FORCE_PATH_STYLE` | direct, proxy | `false` | `true` for RustFS/MinIO (path-style bucket addressing). |
| `GCACHE_S3_ACCESS_KEY_ID` | direct, proxy | *(default credential chain)* | Static access key. If unset, falls back to the AWS SDK's default credential chain (env vars, shared config, IAM role, etc). |
| `GCACHE_S3_SECRET_ACCESS_KEY` | direct, proxy | — | Static secret key. |
| `GCACHE_TTL` | direct, proxy | `168h` (7 days) | How long a cache object lives before it's eligible for bucket-lifecycle deletion, and the window used on refresh. |
| `GCACHE_TTL_REFRESH_THRESHOLD` | direct, proxy | `0.5` | Once less than this fraction of `GCACHE_TTL` remains before expiry, a `Get` hit triggers an async refresh. |
| `GCACHE_GET_TIMEOUT` | direct, proxy, client | `5s` | Per-call timeout for a get (S3, or HTTP-to-proxy in client mode). |
| `GCACHE_PUT_TIMEOUT` | direct, proxy, client | `5s` | Per-call timeout for a put (and the async TTL-refresh copy). |
| `GCACHE_CIRCUIT_BREAKER_MAX_ERRORS` | direct, proxy, client | `10` | Consecutive errors before the breaker trips open (`<= 0` disables it). While open, `get` returns a clean miss and `put` is a silent no-op — a dead backend can never stall a build. |
| `GCACHE_LOG_LEVEL` | all | `info` | `debug`, `info`, `warn`, or `error`. Logs always go to **stderr**, never stdout (stdout is the protocol channel in `direct`/`client` mode). |
| `GCACHE_PROXY_LISTEN_ADDR` | proxy | `:8080` | Address `proxy` listens on. |
| `GCACHE_PROXY_URL` | client | `http://127.0.0.1:8080` | Base URL of the `proxy` instance to forward to. |

`client` mode does not need (and ignores) the `GCACHE_S3_*` variables —
it never talks to S3 directly.

## How the sliding TTL actually works

1. On every `Put`, the object's `Expires` metadata is set to
   `now + GCACHE_TTL`.
2. On every `Get` hit, if the object's current `Expires` has less than
   `GCACHE_TTL_REFRESH_THRESHOLD` of the full TTL window left, an
   asynchronous `CopyObject` (same bucket, same key, onto itself,
   `MetadataDirective=REPLACE`) is fired with a fresh
   `Expires = now + GCACHE_TTL`. This also bumps the object's
   last-modified time, which is what a days-since-last-modified bucket
   lifecycle rule keys off.
3. This refresh is fire-and-forget: it never adds latency to the `Get`
   call `go build` is waiting on, and a refresh failure is logged, not
   propagated.
4. **The actual deletion is a bucket lifecycle rule you provision
   separately** (e.g. "expire objects after N days since last
   modified"). golang-cache only manages whether an object looks
   recently-touched to that rule — it never deletes anything itself.

## Reliability

- A circuit breaker (`GCACHE_CIRCUIT_BREAKER_MAX_ERRORS`) wraps every
  remote call (S3 in `direct`/`proxy`, HTTP-to-proxy in `client`). After
  that many consecutive failures it trips open for a cooldown, then lets
  a single trial call through (half-open) before fully closing again.
  While open: `get` is a clean miss, `put` is a silent no-op. A dead
  endpoint degrades the cache to "no cache" rather than hanging or
  failing the build.
- Per-call timeouts (`GCACHE_GET_TIMEOUT` / `GCACHE_PUT_TIMEOUT`) bound
  every individual S3/HTTP call.
- Object bodies are transparently zstd-compressed before upload and
  decompressed after download (`internal/compress`,
  `github.com/klauspost/compress/zstd`); this is invisible to callers.

## Metrics

Only `golang-cache proxy` exposes `/metrics` (Prometheus exposition
format): `golang_cache_hits_total`, `golang_cache_misses_total`,
`golang_cache_puts_total`, `golang_cache_errors_total`,
`golang_cache_circuit_breaker_trips_total`. `direct`/`client` processes
live for one CI job and aren't worth instrumenting this way.

## Building

```sh
go build -o golang-cache ./cmd/golang-cache
```

A multi-arch container image (for the `proxy` sidecar use case) is
published to `ghcr.io/taliamarine/golang-cache` on tagged releases; see
`Dockerfile`. Cross-compiled `direct`/`client` binaries for
`linux/amd64` and `linux/arm64` are attached to each
[GitHub Release](https://github.com/TaliaMarine/golang-cache/releases).

## Testing

```sh
# Unit tests only (internal/ttl's refresh-threshold logic,
# internal/breaker, internal/compress, internal/cacheproc's protocol
# wiring against a fake backend) — no external services required:
go test ./...

# Also run the S3 integration tests and the end-to-end GOCACHEPROG smoke
# test (a real `go build`, twice, against a real S3-compatible server) —
# both are skipped automatically unless GCACHE_TEST_S3_ENDPOINT is set:
docker run -d --name rustfs -p 9000:9000 \
  -e RUSTFS_ACCESS_KEY=minioadmin -e RUSTFS_SECRET_KEY=minioadmin \
  rustfs/rustfs:1.0.4

export GCACHE_TEST_S3_ENDPOINT=http://localhost:9000
export GCACHE_TEST_S3_ACCESS_KEY_ID=minioadmin
export GCACHE_TEST_S3_SECRET_ACCESS_KEY=minioadmin
go test -race ./...

docker rm -f rustfs
```

The integration tests create their own test bucket(s) if they don't
already exist, so no separate provisioning step is needed beyond
starting the server.

## What was deliberately left out or simplified

- **No deduplication across identical `OutputID`s.** Each `ActionID` is
  stored as its own S3 object even if many actions share the same
  output content. Go's local disk cache does content-addressed
  deduplication; this doesn't. For a homelab-scale cache this is a
  reasonable trade for simplicity, but it means storage usage scales
  with action count, not unique-content count.
- **`Put` buffers through a local temp file**, not a bounded-memory
  stream straight to S3, so that `PutObject` can be called with a known
  `Content-Length` (simpler and more broadly S3-compatible than relying
  on chunked/unsigned-payload streaming, which not every S3-compatible
  server implements the same way). For normal Go build-cache object
  sizes this is a non-issue; it would matter for pathologically large
  cache entries.
- **No automatic circuit-breaker recovery schedule tuning** — the
  half-open retry cooldown is fixed at 30s and isn't exposed as its own
  env var. `GCACHE_CIRCUIT_BREAKER_MAX_ERRORS` and the timeouts cover
  the cases that matter in practice (CI job lifetime is short; `proxy`'s
  longer lifetime tolerates a fixed 30s cooldown fine).
- **The release pipeline is a plain tag-push workflow**, not the
  `release-please`-managed PR/changelog flow used in this user's other
  public Go repos — the approved design doc asked for "a release
  workflow triggered on a version tag", which this delivers directly;
  adopting `release-please` (plus the `cosign`/`trivy` steps those repos
  also use) would be a reasonable later step for consistency but wasn't
  requested here and would have been scope creep on a first cut.
- **No deduplication/garbage-collection tooling beyond the bucket
  lifecycle rule itself** — this repo intentionally doesn't manage the
  lifecycle rule (per-prefix or per-"latest version" policies, etc.);
  that's a separate concern the user is exploring independently.
