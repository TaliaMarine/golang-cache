package storage

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/TaliaMarine/golang-cache/internal/breaker"
	"github.com/TaliaMarine/golang-cache/internal/compress"
	"github.com/TaliaMarine/golang-cache/internal/ttl"
)

// metadata keys stored alongside every object we put, so a later Get (and
// the TTL refresh copy) can recover information that compression /
// S3-side bookkeeping would otherwise lose. S3 metadata keys are
// case-insensitive over the wire, so lookups use a case-insensitive
// helper (see metaGet).
const (
	metaOutputID = "golang-cache-output-id"
	metaOrigSize = "golang-cache-orig-size"
	metaPutTime  = "golang-cache-put-time"
)

// S3Config configures S3Backend.
type S3Config struct {
	Endpoint        string
	Bucket          string
	Region          string
	ForcePathStyle  bool
	AccessKeyID     string
	SecretAccessKey string

	TTL                 time.Duration
	TTLRefreshThreshold float64

	GetTimeout time.Duration
	PutTimeout time.Duration

	CircuitBreakerMaxErrors int
	CircuitBreakerCooldown  time.Duration
}

// Metrics is the subset of counters S3Backend reports to, if any. Callers
// that don't care about metrics (e.g. `direct` mode) can leave this nil.
type Metrics interface {
	IncHits()
	IncMisses()
	IncPuts()
	IncErrors()
	IncCircuitBreakerTrips()
}

// S3Backend implements Backend against any S3-compatible object store
// (RustFS, MinIO, AWS S3, ...), with transparent zstd compression and
// sliding-TTL refresh-on-hit.
type S3Backend struct {
	client *s3.Client
	bucket string
	log    *slog.Logger

	ttl                 time.Duration
	ttlRefreshThreshold float64

	getTimeout time.Duration
	putTimeout time.Duration

	breaker *breaker.Breaker
	metrics Metrics
}

// NewS3Backend builds an S3Backend from cfg. If cfg.AccessKeyID is empty,
// the default AWS credential chain (env vars, shared config, IAM role,
// etc.) is used instead of static credentials.
func NewS3Backend(ctx context.Context, cfg S3Config, log *slog.Logger, m Metrics) (*S3Backend, error) {
	if cfg.Bucket == "" {
		return nil, errors.New("storage: bucket is required")
	}

	var awsCfg aws.Config
	if cfg.AccessKeyID != "" {
		awsCfg = aws.Config{
			Region: cfg.Region,
			Credentials: credentials.NewStaticCredentialsProvider(
				cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		}
	} else {
		loaded, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(cfg.Region))
		if err != nil {
			return nil, fmt.Errorf("loading default AWS config: %w", err)
		}
		awsCfg = loaded
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
		o.UsePathStyle = cfg.ForcePathStyle
	})

	if log == nil {
		log = slog.Default()
	}

	return &S3Backend{
		client:              client,
		bucket:              cfg.Bucket,
		log:                 log,
		ttl:                 cfg.TTL,
		ttlRefreshThreshold: cfg.TTLRefreshThreshold,
		getTimeout:          cfg.GetTimeout,
		putTimeout:          cfg.PutTimeout,
		breaker:             breaker.New(cfg.CircuitBreakerMaxErrors, cfg.CircuitBreakerCooldown),
		metrics:             m,
	}, nil
}

func key(actionID []byte) string {
	return hex.EncodeToString(actionID)
}

// Get implements Backend.
func (s *S3Backend) Get(ctx context.Context, actionID []byte) ([]byte, io.ReadCloser, int64, error) {
	if !s.breaker.Allow() {
		s.incMisses()
		return nil, nil, 0, ErrNotFound
	}

	// Note: cancel is deliberately NOT deferred here (same reasoning as
	// HTTPBackend.Get). GetObject returning only means headers/metadata
	// arrived -- the caller still has to read the whole body afterwards,
	// and an immediately-deferred cancel would abort that read partway
	// through (seen in practice as "context canceled" errors truncating
	// larger objects while small, already-buffered ones happened to
	// survive). On every error path below, cancel explicitly before
	// returning; on success, cancelOnClose defers it to body.Close().
	getCtx, cancel := context.WithTimeout(ctx, s.getTimeout)

	out, err := s.client.GetObject(getCtx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key(actionID)),
	})
	if err != nil {
		cancel()
		if isNotFound(err) {
			s.breaker.RecordSuccess()
			s.incMisses()
			s.log.Debug("cache miss", "action_id", key(actionID))
			return nil, nil, 0, ErrNotFound
		}
		s.recordFailure()
		s.log.Warn("s3 get failed", "action_id", key(actionID), "err", err)
		// A broken backend must look like a clean miss to the caller,
		// never a hard failure that could stall a build.
		return nil, nil, 0, ErrNotFound
	}
	s.breaker.RecordSuccess()

	outputIDHex, _ := metaGet(out.Metadata, metaOutputID)
	outputID, err := hex.DecodeString(outputIDHex)
	if err != nil {
		out.Body.Close()
		cancel()
		s.log.Warn("s3 object missing/invalid output-id metadata", "action_id", key(actionID))
		s.incMisses()
		return nil, nil, 0, ErrNotFound
	}

	var size int64
	if sizeStr, ok := metaGet(out.Metadata, metaOrigSize); ok {
		size, _ = strconv.ParseInt(sizeStr, 10, 64)
	}

	body, err := compress.DecompressingReader(out.Body)
	if err != nil {
		out.Body.Close()
		cancel()
		s.log.Warn("s3 object failed to decompress", "action_id", key(actionID), "err", err)
		s.incMisses()
		return nil, nil, 0, ErrNotFound
	}

	s.incHits()
	s.log.Debug("cache hit", "action_id", key(actionID))
	s.maybeRefresh(key(actionID), out.Expires, out.Metadata)

	return outputID, &cancelOnClose{ReadCloser: body, cancel: cancel}, size, nil
}

// maybeRefresh fires an asynchronous CopyObject-onto-self to bump both
// Expires and LastModified, if the object is within the refresh threshold
// of expiring. It must never block the caller: Get has already returned
// (or is about to) by the time this matters to `go build`.
func (s *S3Backend) maybeRefresh(k string, expires *time.Time, md map[string]string) {
	now := time.Now()
	var exp time.Time
	if expires != nil {
		exp = *expires
	}
	if !ttl.ShouldRefresh(now, exp, s.ttl, s.ttlRefreshThreshold) {
		return
	}

	go func() {
		if !s.breaker.Allow() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), s.putTimeout)
		defer cancel()

		copySource := fmt.Sprintf("%s/%s", s.bucket, url.PathEscape(k))
		newExpiry := ttl.NewExpiry(now, s.ttl)

		_, err := s.client.CopyObject(ctx, &s3.CopyObjectInput{
			Bucket:            aws.String(s.bucket),
			Key:               aws.String(k),
			CopySource:        aws.String(copySource),
			MetadataDirective: s3types.MetadataDirectiveReplace,
			Metadata:          md,
			Expires:           aws.Time(newExpiry),
		})
		if err != nil {
			s.recordFailure()
			s.log.Warn("ttl refresh copy failed", "key", k, "err", err)
			return
		}
		s.breaker.RecordSuccess()
		s.log.Debug("ttl refresh copy succeeded", "key", k, "new_expiry", newExpiry)
	}()
}

// Put implements Backend.
func (s *S3Backend) Put(ctx context.Context, actionID, outputID []byte, body io.Reader, size int64) error {
	if !s.breaker.Allow() {
		s.log.Warn("circuit breaker open: dropping put", "action_id", key(actionID))
		return nil
	}

	tmp, err := os.CreateTemp("", "golang-cache-put-*")
	if err != nil {
		return fmt.Errorf("creating staging temp file: %w", err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	cr := compress.CompressingReader(body)
	defer cr.Close()

	compressedSize, err := io.Copy(tmp, cr)
	if err != nil {
		return fmt.Errorf("compressing body: %w", err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seeking staging temp file: %w", err)
	}

	putCtx, cancel := context.WithTimeout(ctx, s.putTimeout)
	defer cancel()

	now := time.Now()
	_, err = s.client.PutObject(putCtx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key(actionID)),
		Body:          tmp,
		ContentLength: aws.Int64(compressedSize),
		Expires:       aws.Time(ttl.NewExpiry(now, s.ttl)),
		Metadata: map[string]string{
			metaOutputID: hex.EncodeToString(outputID),
			metaOrigSize: strconv.FormatInt(size, 10),
			metaPutTime:  now.Format(time.RFC3339),
		},
	})
	if err != nil {
		s.recordFailure()
		s.log.Warn("s3 put failed", "action_id", key(actionID), "err", err)
		// Per the reliability contract, put errors are logged, not
		// propagated: a cache write failure must never fail the build.
		return nil
	}
	s.breaker.RecordSuccess()
	s.incPuts()
	s.log.Debug("cache put", "action_id", key(actionID))
	return nil
}

func (s *S3Backend) recordFailure() {
	wasTripped := s.breaker.Tripped()
	s.breaker.RecordFailure()
	s.incErrors()
	if !wasTripped && s.breaker.Tripped() {
		s.incCircuitBreakerTrips()
		s.log.Error("circuit breaker tripped open")
	}
}

func (s *S3Backend) incHits() {
	if s.metrics != nil {
		s.metrics.IncHits()
	}
}
func (s *S3Backend) incMisses() {
	if s.metrics != nil {
		s.metrics.IncMisses()
	}
}
func (s *S3Backend) incPuts() {
	if s.metrics != nil {
		s.metrics.IncPuts()
	}
}
func (s *S3Backend) incErrors() {
	if s.metrics != nil {
		s.metrics.IncErrors()
	}
}
func (s *S3Backend) incCircuitBreakerTrips() {
	if s.metrics != nil {
		s.metrics.IncCircuitBreakerTrips()
	}
}

// metaGet looks up key in md case-insensitively: different S3-compatible
// servers (and SDK versions) are inconsistent about the casing of
// user-metadata keys they hand back.
func metaGet(md map[string]string, key string) (string, bool) {
	for k, v := range md {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return "", false
}

func isNotFound(err error) bool {
	var nsk *s3types.NoSuchKey
	if errors.As(err, &nsk) {
		return true
	}
	var nf *s3types.NotFound
	if errors.As(err, &nf) {
		return true
	}
	// Some S3-compatible servers return a generic APIError with code
	// "NoSuchKey" or "NotFound" rather than the typed errors above.
	var apiErr interface{ ErrorCode() string }
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return true
		}
	}
	return false
}
