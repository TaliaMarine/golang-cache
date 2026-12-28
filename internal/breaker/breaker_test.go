package breaker

import (
	"testing"
	"time"
)

func TestBreaker_TripsAfterMaxConsecutiveErrors(t *testing.T) {
	b := New(3, time.Hour)

	for i := 0; i < 2; i++ {
		if !b.Allow() {
			t.Fatalf("expected Allow() to be true before tripping (i=%d)", i)
		}
		b.RecordFailure()
	}
	if b.Tripped() {
		t.Fatalf("breaker should not be tripped after only 2 failures")
	}

	if !b.Allow() {
		t.Fatalf("expected Allow() to be true for the 3rd attempt")
	}
	b.RecordFailure()

	if !b.Tripped() {
		t.Fatalf("expected breaker to be tripped after 3 consecutive failures")
	}
	if b.Allow() {
		t.Fatalf("expected Allow() to be false while tripped and within cooldown")
	}
}

func TestBreaker_SuccessResetsConsecutiveCount(t *testing.T) {
	b := New(3, time.Hour)
	b.RecordFailure()
	b.RecordFailure()
	b.RecordSuccess()
	b.RecordFailure()
	b.RecordFailure()
	if b.Tripped() {
		t.Fatalf("breaker should not trip: success should have reset the consecutive-failure count")
	}
}

func TestBreaker_HalfOpenAfterCooldown(t *testing.T) {
	b := New(1, 10*time.Millisecond)
	b.RecordFailure()
	if !b.Tripped() {
		t.Fatalf("expected breaker to be tripped after 1 failure with max=1")
	}
	if b.Allow() {
		t.Fatalf("expected Allow() to be false immediately after tripping")
	}

	time.Sleep(20 * time.Millisecond)

	if !b.Allow() {
		t.Fatalf("expected a half-open trial call to be allowed after cooldown")
	}
	// A second concurrent call shouldn't also be let through.
	if b.Allow() {
		t.Fatalf("expected only one half-open trial call to be allowed at a time")
	}

	b.RecordSuccess()
	if b.Tripped() {
		t.Fatalf("expected breaker to close after a successful half-open trial")
	}
	if !b.Allow() {
		t.Fatalf("expected Allow() to be true after the breaker closed")
	}
}

func TestBreaker_DisabledWhenMaxErrorsNonPositive(t *testing.T) {
	b := New(0, time.Hour)
	for i := 0; i < 100; i++ {
		b.RecordFailure()
	}
	if b.Tripped() {
		t.Fatalf("breaker with maxConsecutiveErrors<=0 should never trip")
	}
	if !b.Allow() {
		t.Fatalf("breaker with maxConsecutiveErrors<=0 should always allow")
	}
}
