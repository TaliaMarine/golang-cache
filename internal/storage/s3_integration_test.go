package storage_test

// Integration test for S3Backend against a real S3-compatible server. It's
// skipped unless GCACHE_TEST_S3_ENDPOINT is set, which CI sets up to point
// at a MinIO service container (see .github/workflows/ci.yml); locally you
// can run your own (e.g. `docker run -p 9000:9000 minio/minio server /data`)
// and export the same env vars to exercise it.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/TaliaMarine/golang-cache/internal/storage"
)

// ensureBucket creates bucket if it doesn't already exist, so CI only
// needs to start a bare S3-compatible service container (no separate
// bucket-provisioning step) and local runs against a freshly-started
// MinIO/RustFS work the same way.
func ensureBucket(t *testing.T, endpoint, bucket string) {
	t.Helper()
	client, _ := rawTestClientFor(endpoint)
	_, err := client.CreateBucket(context.Background(), &s3.CreateBucketInput{
		Bucket: aws.String(bucket),
	})
	if err == nil {
		return
	}
	// Both MinIO and RustFS are expected to report one of these on a
	// repeat creation; anything else is a real failure.
	msg := err.Error()
	if strings.Contains(msg, "BucketAlreadyOwnedByYou") || strings.Contains(msg, "BucketAlreadyExists") {
		return
	}
	t.Fatalf("CreateBucket(%s): %v", bucket, err)
}

func testBackend(t *testing.T) *storage.S3Backend {
	t.Helper()
	endpoint := os.Getenv("GCACHE_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("GCACHE_TEST_S3_ENDPOINT not set; skipping S3 integration test")
	}
	bucket := os.Getenv("GCACHE_TEST_S3_BUCKET")
	if bucket == "" {
		bucket = "golang-cache-test"
	}
	ensureBucket(t, endpoint, bucket)

	backend, err := storage.NewS3Backend(context.Background(), storage.S3Config{
		Endpoint:                endpoint,
		Bucket:                  bucket,
		Region:                  envOr("GCACHE_TEST_S3_REGION", "us-east-1"),
		ForcePathStyle:          true,
		AccessKeyID:             envOr("GCACHE_TEST_S3_ACCESS_KEY_ID", "minioadmin"),
		SecretAccessKey:         envOr("GCACHE_TEST_S3_SECRET_ACCESS_KEY", "minioadmin"),
		TTL:                     time.Hour,
		TTLRefreshThreshold:     0.5,
		GetTimeout:              10 * time.Second,
		PutTimeout:              10 * time.Second,
		CircuitBreakerMaxErrors: 10,
	}, slog.Default(), nil)
	if err != nil {
		t.Fatalf("NewS3Backend: %v", err)
	}
	return backend
}

// rawTestClient builds a plain s3.Client against the same test server, so
// tests can inspect object metadata (Expires, LastModified) directly
// rather than through S3Backend's own abstractions.
func rawTestClient(t *testing.T) (*s3.Client, string) {
	t.Helper()
	endpoint := os.Getenv("GCACHE_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("GCACHE_TEST_S3_ENDPOINT not set; skipping S3 integration test")
	}
	bucket := envOr("GCACHE_TEST_S3_BUCKET", "golang-cache-test")
	client, _ := rawTestClientFor(endpoint)
	return client, bucket
}

// rawTestClientFor builds a plain s3.Client against endpoint using the
// same GCACHE_TEST_S3_* credential/region env vars as testBackend.
func rawTestClientFor(endpoint string) (*s3.Client, string) {
	bucket := envOr("GCACHE_TEST_S3_BUCKET", "golang-cache-test")
	cfg := aws.Config{
		Region: envOr("GCACHE_TEST_S3_REGION", "us-east-1"),
		Credentials: credentials.NewStaticCredentialsProvider(
			envOr("GCACHE_TEST_S3_ACCESS_KEY_ID", "minioadmin"),
			envOr("GCACHE_TEST_S3_SECRET_ACCESS_KEY", "minioadmin"), ""),
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})
	return client, bucket
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func randomID(t *testing.T) []byte {
	t.Helper()
	id := make([]byte, 32)
	if _, err := io.ReadFull(timeSeededReader{}, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// timeSeededReader is a trivial, dependency-free source of distinct bytes
// across test runs/cases; cryptographic randomness isn't needed here, we
// just need action IDs that don't collide between subtests.
type timeSeededReader struct{}

var counter int64

func (timeSeededReader) Read(p []byte) (int, error) {
	counter++
	now := time.Now().UnixNano() + counter
	for i := range p {
		p[i] = byte(now >> uint(8*(i%8)))
		now = now*6364136223846793005 + 1
	}
	return len(p), nil
}

func TestS3Backend_PutThenGet_RoundTrips(t *testing.T) {
	backend := testBackend(t)
	ctx := context.Background()

	actionID := randomID(t)
	outputID := randomID(t)
	body := []byte("golang-cache integration test payload")

	if err := backend.Put(ctx, actionID, outputID, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("Put: %v", err)
	}

	gotOutputID, gotBody, gotSize, err := backend.Get(ctx, actionID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer gotBody.Close()

	if !bytes.Equal(gotOutputID, outputID) {
		t.Errorf("OutputID = %x, want %x", gotOutputID, outputID)
	}
	if gotSize != int64(len(body)) {
		t.Errorf("Size = %d, want %d", gotSize, len(body))
	}
	got, err := io.ReadAll(gotBody)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Errorf("body = %q, want %q", got, body)
	}
}

// TestS3Backend_Get_FullBodyReadableAfterReturn is a regression test for a
// bug where Get's context was cancelled (via a deferred cancel) the instant
// Get returned, before the caller had a chance to read the body it was
// just handed -- fine for small, already-buffered bodies, but it truncated
// reads of anything still streaming off the wire (observed as "unexpected
// EOF" / "context canceled" against a real RustFS backend). Uses
// incompressible random data so compression can't shrink it down to
// something fully buffered by the time Get returns.
func TestS3Backend_Get_FullBodyReadableAfterReturn(t *testing.T) {
	backend := testBackend(t)
	ctx := context.Background()

	actionID := randomID(t)
	outputID := randomID(t)
	body := make([]byte, 4<<20) // 4 MiB, incompressible
	if _, err := rand.Read(body); err != nil {
		t.Fatalf("generating random body: %v", err)
	}

	if err := backend.Put(ctx, actionID, outputID, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("Put: %v", err)
	}

	_, gotBody, gotSize, err := backend.Get(ctx, actionID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer gotBody.Close()

	if gotSize != int64(len(body)) {
		t.Fatalf("Size = %d, want %d", gotSize, len(body))
	}
	got, err := io.ReadAll(gotBody)
	if err != nil {
		t.Fatalf("reading body after Get returned: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("body round trip mismatch (got %d bytes, want %d)", len(got), len(body))
	}
}

func TestS3Backend_Get_Miss(t *testing.T) {
	backend := testBackend(t)
	ctx := context.Background()

	_, _, _, err := backend.Get(ctx, randomID(t))
	if !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Get on unknown key: err = %v, want ErrNotFound", err)
	}
}

func TestS3Backend_Put_LargeCompressibleBody(t *testing.T) {
	backend := testBackend(t)
	ctx := context.Background()

	actionID := randomID(t)
	outputID := randomID(t)
	body := bytes.Repeat([]byte("golang-cache-compressible-chunk-"), 100_000) // a few MB

	if err := backend.Put(ctx, actionID, outputID, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("Put: %v", err)
	}

	_, gotBody, gotSize, err := backend.Get(ctx, actionID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer gotBody.Close()

	if gotSize != int64(len(body)) {
		t.Fatalf("Size = %d, want %d", gotSize, len(body))
	}
	got, err := io.ReadAll(gotBody)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("large body round trip mismatch (got %d bytes, want %d)", len(got), len(body))
	}
}

// TestS3Backend_RefreshOnHit exercises the headline sliding-TTL feature
// end to end against a real server: Put with a short TTL, wait past the
// refresh threshold, Get (which should trigger an async refresh), then
// read the object's raw Expires/LastModified via a plain s3.Client to
// confirm they were actually bumped.
func TestS3Backend_RefreshOnHit(t *testing.T) {
	endpoint := os.Getenv("GCACHE_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("GCACHE_TEST_S3_ENDPOINT not set; skipping S3 integration test")
	}

	ctx := context.Background()
	bucket := envOr("GCACHE_TEST_S3_BUCKET", "golang-cache-test")
	ensureBucket(t, endpoint, bucket)

	actionID := randomID(t)
	outputID := randomID(t)
	body := []byte("refresh-on-hit payload")

	ttl := 2 * time.Second
	backend, err := storage.NewS3Backend(ctx, storage.S3Config{
		Endpoint:                endpoint,
		Bucket:                  bucket,
		Region:                  envOr("GCACHE_TEST_S3_REGION", "us-east-1"),
		ForcePathStyle:          true,
		AccessKeyID:             envOr("GCACHE_TEST_S3_ACCESS_KEY_ID", "minioadmin"),
		SecretAccessKey:         envOr("GCACHE_TEST_S3_SECRET_ACCESS_KEY", "minioadmin"),
		TTL:                     ttl,
		TTLRefreshThreshold:     0.9, // refresh on essentially any Get within the window
		GetTimeout:              10 * time.Second,
		PutTimeout:              10 * time.Second,
		CircuitBreakerMaxErrors: 10,
	}, slog.Default(), nil)
	if err != nil {
		t.Fatalf("NewS3Backend: %v", err)
	}

	if err := backend.Put(ctx, actionID, outputID, bytes.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("Put: %v", err)
	}

	raw, bucket := rawTestClient(t)
	before, err := raw.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(hex.EncodeToString(actionID)),
	})
	if err != nil {
		t.Fatalf("HeadObject (before): %v", err)
	}
	if before.Expires == nil {
		t.Fatalf("expected Expires to be set after Put")
	}
	beforeExpires := *before.Expires
	beforeModified := *before.LastModified

	// Let a little time pass so the refresh copy's new Expires is
	// observably later than the original.
	time.Sleep(1100 * time.Millisecond)

	_, body2, _, err := backend.Get(ctx, actionID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	body2.Close()

	// The refresh copy is asynchronous; give it a moment to land.
	var after *s3.HeadObjectOutput
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		after, err = raw.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String(hex.EncodeToString(actionID)),
		})
		if err != nil {
			t.Fatalf("HeadObject (after): %v", err)
		}
		if after.Expires != nil && after.Expires.After(beforeExpires) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	if after.Expires == nil || !after.Expires.After(beforeExpires) {
		t.Fatalf("Expires was not refreshed: before=%v after=%v", beforeExpires, after.Expires)
	}
	if !after.LastModified.After(beforeModified) {
		t.Fatalf("LastModified was not bumped by the refresh copy: before=%v after=%v", beforeModified, after.LastModified)
	}
}
