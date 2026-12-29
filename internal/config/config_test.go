package config

import "testing"

func TestLoad_TTLRefreshThresholdOutOfRange(t *testing.T) {
	for _, v := range []string{"1.5", "-0.1"} {
		t.Setenv("GCACHE_TTL_REFRESH_THRESHOLD", v)
		if _, err := Load(); err == nil {
			t.Errorf("Load() with GCACHE_TTL_REFRESH_THRESHOLD=%q: want error, got nil", v)
		}
	}
}

func TestLoad_TTLRefreshThresholdInRange(t *testing.T) {
	for _, v := range []string{"0", "0.5", "1"} {
		t.Setenv("GCACHE_TTL_REFRESH_THRESHOLD", v)
		if _, err := Load(); err != nil {
			t.Errorf("Load() with GCACHE_TTL_REFRESH_THRESHOLD=%q: unexpected error: %v", v, err)
		}
	}
}
