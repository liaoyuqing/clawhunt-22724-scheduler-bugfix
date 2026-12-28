package retry

import (
	"testing"
	"time"
)

func TestBackoffFirstAttemptIsBaseDelay(t *testing.T) {
	if got := Backoff(1); got != time.Second {
		t.Fatalf("Backoff(1)=%s, want 1s", got)
	}
}

func TestBackoffSecondAttemptDoubles(t *testing.T) {
	if got := Backoff(2); got != 2*time.Second {
		t.Fatalf("Backoff(2)=%s, want 2s", got)
	}
}

func TestBackoffThirdAttemptQuadruples(t *testing.T) {
	if got := Backoff(3); got != 4*time.Second {
		t.Fatalf("Backoff(3)=%s, want 4s", got)
	}
}

func TestBackoffFourthAttemptIsEightSeconds(t *testing.T) {
	if got := Backoff(4); got != 8*time.Second {
		t.Fatalf("Backoff(4)=%s, want 8s", got)
	}
}

func TestBackoffFifthAttemptIsSixteenSeconds(t *testing.T) {
	if got := Backoff(5); got != 16*time.Second {
		t.Fatalf("Backoff(5)=%s, want 16s", got)
	}
}

func TestBackoffZeroAttemptTreatedAsFirst(t *testing.T) {
	if got := Backoff(0); got != time.Second {
		t.Fatalf("Backoff(0)=%s, want 1s", got)
	}
}

func TestBackoffNegativeAttemptTreatedAsFirst(t *testing.T) {
	if got := Backoff(-3); got != time.Second {
		t.Fatalf("Backoff(-3)=%s, want 1s", got)
	}
}

func TestBackoffSmallAttemptsStayUnderMaxDelay(t *testing.T) {
	for a := 1; a <= 10; a++ {
		if got := Backoff(a); got <= 0 || got > MaxDelay {
			t.Fatalf("Backoff(%d)=%s, want in (0, %s]", a, got, MaxDelay)
		}
	}
}

func TestBackoffIsMonotonicForSmallAttempts(t *testing.T) {
	prev := time.Duration(0)
	for a := 1; a <= 10; a++ {
		got := Backoff(a)
		if got < prev {
			t.Fatalf("Backoff(%d)=%s decreased from %s", a, got, prev)
		}
		prev = got
	}
}

func TestBackoffBaseAndMaxConstants(t *testing.T) {
	if BaseDelay != time.Second {
		t.Fatalf("BaseDelay=%s, want 1s", BaseDelay)
	}
	if MaxDelay != time.Hour {
		t.Fatalf("MaxDelay=%s, want 1h", MaxDelay)
	}
}
