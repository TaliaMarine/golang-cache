// Package e2e contains a small, non-exhaustive smoke test proving the
// GOCACHEPROG wiring actually works end to end: a real `go build`, with
// GOCACHEPROG pointed at a real `golang-cache direct` binary talking to a
// real S3-compatible test server, run twice from two independently-fresh
// local build caches. The second run should hit the remote cache for
// everything the first run populated.
//
// It's skipped unless GCACHE_TEST_S3_ENDPOINT is set (see
// internal/storage's integration test for the same convention; CI points
// this at a MinIO service container).
package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// createTestBucket makes a freshly-named bucket so this test is isolated
// from any cache state left over by a previous run, and returns its name.
func createTestBucket(t *testing.T, endpoint string) string {
	t.Helper()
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
	bucket := fmt.Sprintf("golang-cache-e2e-%d", time.Now().UnixNano())
	if _, err := client.CreateBucket(context.Background(), &s3.CreateBucketInput{
		Bucket: aws.String(bucket),
	}); err != nil {
		t.Fatalf("CreateBucket(%s): %v", bucket, err)
	}
	return bucket
}

// buildGolangCache compiles the golang-cache binary under test into dir.
func buildGolangCache(t *testing.T, dir string) string {
	t.Helper()
	moduleRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(dir, "golang-cache")
	cmd := exec.Command("go", "build", "-o", binPath, "./cmd/golang-cache")
	cmd.Dir = moduleRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("building golang-cache: %v\n%s", err, out)
	}
	return binPath
}

// writeSmokeModule writes a tiny, self-contained Go module whose build
// pulls in a handful of stdlib packages, so there's a nontrivial number
// of compile actions to be cached.
func writeSmokeModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	goMod := "module smoketest\n\ngo 1.24\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	main := `package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
)

func main() {
	sum := sha256.Sum256([]byte("golang-cache smoke test"))
	_ = http.StatusOK
	_ = strings.ToUpper
	fmt.Println(hex.EncodeToString(sum[:]))
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runBuild runs `go build ./...` inside moduleDir with a fresh, empty
// GOCACHE (simulating a new ephemeral CI pod with no warm local cache)
// and GOCACHEPROG pointed at golang-cache's "direct" mode. It returns the
// combined stderr/stdout output (golang-cache's own debug logs land on
// stderr, which `go` passes through) and elapsed wall time.
func runBuild(t *testing.T, moduleDir, binPath, bucket, endpoint string) (string, time.Duration) {
	t.Helper()
	gocache := t.TempDir()

	cmd := exec.Command("go", "build", "-o", filepath.Join(t.TempDir(), "out"), "./...")
	cmd.Dir = moduleDir
	cmd.Env = append(os.Environ(),
		"GOCACHE="+gocache,
		"GOCACHEPROG="+binPath+" direct",
		"GCACHE_S3_ENDPOINT="+endpoint,
		"GCACHE_S3_BUCKET="+bucket,
		"GCACHE_S3_REGION="+envOr("GCACHE_TEST_S3_REGION", "us-east-1"),
		"GCACHE_S3_FORCE_PATH_STYLE=true",
		"GCACHE_S3_ACCESS_KEY_ID="+envOr("GCACHE_TEST_S3_ACCESS_KEY_ID", "minioadmin"),
		"GCACHE_S3_SECRET_ACCESS_KEY="+envOr("GCACHE_TEST_S3_SECRET_ACCESS_KEY", "minioadmin"),
		"GCACHE_LOG_LEVEL=debug",
	)

	start := time.Now()
	out, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	return string(out), elapsed
}

func TestSmoke_GOCACHEPROGRoundTrip(t *testing.T) {
	endpoint := os.Getenv("GCACHE_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("GCACHE_TEST_S3_ENDPOINT not set; skipping end-to-end smoke test")
	}

	bucket := createTestBucket(t, endpoint)
	binDir := t.TempDir()
	binPath := buildGolangCache(t, binDir)
	moduleDir := writeSmokeModule(t)

	firstOut, firstElapsed := runBuild(t, moduleDir, binPath, bucket, endpoint)
	firstPuts := strings.Count(firstOut, `msg="cache put"`)
	firstHits := strings.Count(firstOut, `msg="cache hit"`)
	t.Logf("first build: elapsed=%v puts=%d hits=%d", firstElapsed, firstPuts, firstHits)
	if firstPuts == 0 {
		t.Fatalf("expected the first build (cold remote cache) to populate the cache with at least one put; got 0")
	}

	secondOut, secondElapsed := runBuild(t, moduleDir, binPath, bucket, endpoint)
	secondPuts := strings.Count(secondOut, `msg="cache put"`)
	secondHits := strings.Count(secondOut, `msg="cache hit"`)
	t.Logf("second build: elapsed=%v puts=%d hits=%d", secondElapsed, secondPuts, secondHits)

	if secondHits == 0 {
		t.Fatalf("expected the second build (fresh local GOCACHE, warm remote cache) to reuse cached results via at least one cache hit; got 0 hits.\nfirst build output:\n%s\nsecond build output:\n%s", firstOut, secondOut)
	}
	if secondHits <= firstHits {
		t.Errorf("expected the second build to see more cache hits than the first (first=%d, second=%d)", firstHits, secondHits)
	}
}
