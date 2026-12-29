// Package config loads golang-cache's configuration from GCACHE_*
// environment variables.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"
)

// Config holds all tunables for golang-cache, loaded from environment
// variables prefixed GCACHE_ (deliberately not GOCACHE_, to avoid
// colliding with Go's own GOCACHE env var).
type Config struct {
	S3Endpoint        string
	S3Bucket          string
	S3Region          string
	S3ForcePathStyle  bool
	S3AccessKeyID     string
	S3SecretAccessKey string

	TTL                 time.Duration
	TTLRefreshThreshold float64

	GetTimeout time.Duration
	PutTimeout time.Duration

	CircuitBreakerMaxErrors int

	LogLevel string

	// ProxyListenAddr is only used by `golang-cache proxy`.
	ProxyListenAddr string

	// ProxyURL is only used by `golang-cache client`: the HTTP(S) base URL
	// of a running `golang-cache proxy` to forward get/put requests to.
	ProxyURL string
}

// Load reads configuration from the environment, applying the documented
// defaults for anything unset. It returns an error if a set variable
// fails to parse. GCACHE_S3_BUCKET is not validated here since it's only
// required by modes that actually talk to S3 directly (direct, proxy);
// call RequireS3Bucket from those.
func Load() (*Config, error) {
	c := &Config{
		S3Endpoint:              os.Getenv("GCACHE_S3_ENDPOINT"),
		S3Bucket:                os.Getenv("GCACHE_S3_BUCKET"),
		S3Region:                getEnvDefault("GCACHE_S3_REGION", "us-east-1"),
		S3AccessKeyID:           os.Getenv("GCACHE_S3_ACCESS_KEY_ID"),
		S3SecretAccessKey:       os.Getenv("GCACHE_S3_SECRET_ACCESS_KEY"),
		LogLevel:                getEnvDefault("GCACHE_LOG_LEVEL", "info"),
		ProxyListenAddr:         getEnvDefault("GCACHE_PROXY_LISTEN_ADDR", ":8080"),
		ProxyURL:                getEnvDefault("GCACHE_PROXY_URL", "http://127.0.0.1:8080"),
		TTLRefreshThreshold:     0.5,
		CircuitBreakerMaxErrors: 10,
		GetTimeout:              5 * time.Second,
		PutTimeout:              5 * time.Second,
		TTL:                     168 * time.Hour,
	}

	var err error
	if v := os.Getenv("GCACHE_S3_FORCE_PATH_STYLE"); v != "" {
		if c.S3ForcePathStyle, err = strconv.ParseBool(v); err != nil {
			return nil, fmt.Errorf("GCACHE_S3_FORCE_PATH_STYLE: %w", err)
		}
	}
	if v := os.Getenv("GCACHE_TTL"); v != "" {
		if c.TTL, err = time.ParseDuration(v); err != nil {
			return nil, fmt.Errorf("GCACHE_TTL: %w", err)
		}
	}
	if v := os.Getenv("GCACHE_TTL_REFRESH_THRESHOLD"); v != "" {
		if c.TTLRefreshThreshold, err = strconv.ParseFloat(v, 64); err != nil {
			return nil, fmt.Errorf("GCACHE_TTL_REFRESH_THRESHOLD: %w", err)
		}
		if c.TTLRefreshThreshold < 0 || c.TTLRefreshThreshold > 1 {
			return nil, fmt.Errorf("GCACHE_TTL_REFRESH_THRESHOLD: %v out of range [0,1]", c.TTLRefreshThreshold)
		}
	}
	if v := os.Getenv("GCACHE_GET_TIMEOUT"); v != "" {
		if c.GetTimeout, err = time.ParseDuration(v); err != nil {
			return nil, fmt.Errorf("GCACHE_GET_TIMEOUT: %w", err)
		}
	}
	if v := os.Getenv("GCACHE_PUT_TIMEOUT"); v != "" {
		if c.PutTimeout, err = time.ParseDuration(v); err != nil {
			return nil, fmt.Errorf("GCACHE_PUT_TIMEOUT: %w", err)
		}
	}
	if v := os.Getenv("GCACHE_CIRCUIT_BREAKER_MAX_ERRORS"); v != "" {
		if c.CircuitBreakerMaxErrors, err = strconv.Atoi(v); err != nil {
			return nil, fmt.Errorf("GCACHE_CIRCUIT_BREAKER_MAX_ERRORS: %w", err)
		}
	}

	return c, nil
}

// RequireS3Bucket returns an error if S3Bucket is unset. Call this from
// any mode (direct, proxy) that talks to S3 directly; `client` mode
// doesn't need it, since it only ever talks to a proxy over HTTP.
func (c *Config) RequireS3Bucket() error {
	if c.S3Bucket == "" {
		return fmt.Errorf("GCACHE_S3_BUCKET is required")
	}
	return nil
}

func getEnvDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Logger builds a slog.Logger writing to stderr at the configured level.
// Logging to stderr (not stdout) matters in `direct` mode: stdout is the
// GOCACHEPROG wire protocol channel to the go command, and must contain
// nothing but protocol JSON.
func (c *Config) Logger() *slog.Logger {
	var level slog.Level
	if err := level.UnmarshalText([]byte(c.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	return slog.New(h)
}
