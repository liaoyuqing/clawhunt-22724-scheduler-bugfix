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
// failed attempt the delay is BaseDelay.
func Backoff(attemptUsed int) time.Duration {
	if attemptUsed < 1 {
		attemptUsed = 1
	}
	seconds := int32(1) << (attemptUsed - 1)
	return time.Duration(seconds) * time.Second
}
