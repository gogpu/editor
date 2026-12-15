//go:build !windows

package document

import "time"

var timerBase = time.Now()

// timerNow returns a monotonic nanosecond timestamp.
func timerNow() int64 {
	return int64(time.Since(timerBase))
}

// timerDuration converts a nanosecond delta into a time.Duration.
func timerDuration(ticks int64) time.Duration {
	if ticks <= 0 {
		return 0
	}
	return time.Duration(ticks)
}
