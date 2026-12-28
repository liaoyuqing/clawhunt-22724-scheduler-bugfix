// Package retry computes retry backoff delays for failed scheduler tasks.
package retry

import "time"

const (
	// BaseDelay is the delay after the first failed attempt.
	BaseDelay = time.Second
	// MaxDelay is the ceiling for a backoff delay.
	MaxDelay = time.Hour
)

// Backoff returns the delay before the next attempt after attemptUsed
// attempts have already been made. attemptUsed is 1-based: after the first
// failed attempt the delay is BaseDelay. The delay doubles per attempt and
// saturates at MaxDelay without integer overflow.
func Backoff(attemptUsed int) time.Duration {
	if attemptUsed < 1 {
		attemptUsed = 1
	}
	delay := BaseDelay
	for i := 1; i < attemptUsed; i++ {
		if delay >= MaxDelay/2 {
			return MaxDelay
		}
		delay *= 2
	}
	if delay > MaxDelay {
		return MaxDelay
	}
	return delay
}
