package ttl

import (
	"testing"
	"time"
)

func TestShouldRefresh(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	window := 168 * time.Hour // 7 days
	threshold := 0.5          // refresh once less than half the window remains

	tests := []struct {
		name    string
		expires time.Time
		want    bool
	}{
		{
			name:    "zero expires is treated as needing a refresh",
			expires: time.Time{},
			want:    true,
		},
		{
			name:    "fresh object, far from expiry",
			expires: now.Add(6 * 24 * time.Hour), // 6 days left, > 3.5 day threshold
			want:    false,
		},
		{
			name:    "exactly at threshold is not yet refreshed",
			expires: now.Add(84 * time.Hour), // exactly half the window
			want:    false,
		},
		{
			name:    "just under threshold needs a refresh",
			expires: now.Add(83*time.Hour + 59*time.Minute),
			want:    true,
		},
		{
			name:    "about to expire needs a refresh",
			expires: now.Add(1 * time.Minute),
			want:    true,
		},
		{
			name:    "already expired is left alone",
			expires: now.Add(-1 * time.Minute),
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ShouldRefresh(now, tt.expires, window, threshold)
			if got != tt.want {
				t.Errorf("ShouldRefresh(now, %v, %v, %v) = %v, want %v",
					tt.expires, window, threshold, got, tt.want)
			}
		})
	}
}

func TestShouldRefresh_DifferentThresholds(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	window := 100 * time.Hour

	tests := []struct {
		threshold float64
		remaining time.Duration
		want      bool
	}{
		{threshold: 0.1, remaining: 20 * time.Hour, want: false},
		{threshold: 0.1, remaining: 5 * time.Hour, want: true},
		{threshold: 0.9, remaining: 95 * time.Hour, want: false}, // 95h > 90h threshold
		{threshold: 0.9, remaining: 85 * time.Hour, want: true},  // 85h < 90h threshold
		{threshold: 0.0, remaining: 1 * time.Hour, want: false},  // never refresh if threshold is 0
		{threshold: 1.0, remaining: 99 * time.Hour, want: true},  // always refresh (short of expired) if threshold is 1
	}

	for _, tt := range tests {
		expires := now.Add(tt.remaining)
		got := ShouldRefresh(now, expires, window, tt.threshold)
		if got != tt.want {
			t.Errorf("threshold=%v remaining=%v: got %v, want %v", tt.threshold, tt.remaining, got, tt.want)
		}
	}
}

func TestNewExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ttlWindow := 24 * time.Hour
	got := NewExpiry(now, ttlWindow)
	want := now.Add(24 * time.Hour)
	if !got.Equal(want) {
		t.Errorf("NewExpiry() = %v, want %v", got, want)
	}
}
