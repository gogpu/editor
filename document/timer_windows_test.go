//go:build windows

package document

import (
	"syscall"
	"time"
	"unsafe"
)

// The Windows time.Now clock has coarse tick granularity on some hosts
// (measured ~0.5 ms), which cannot time a sub-microsecond operation. The
// performance-call counter has 100 ns resolution, so timing gates use it
// directly through kernel32.
var (
	qpcProc  = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceCounter")
	qpfProc  = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceFrequency")
	qpcTicks = readQPCFreq()
)

func readQPCFreq() int64 {
	var f int64
	r1, _, _ := qpfProc.Call(uintptr(unsafe.Pointer(&f)))
	if r1 == 0 || f <= 0 {
		panic("document tests: QueryPerformanceFrequency failed")
	}
	return f
}

// timerNow returns a monotonic tick count.
func timerNow() int64 {
	var c int64
	r1, _, _ := qpcProc.Call(uintptr(unsafe.Pointer(&c)))
	if r1 == 0 {
		panic("document tests: QueryPerformanceCounter failed")
	}
	return c
}

// timerDuration converts a tick delta into a time.Duration.
func timerDuration(ticks int64) time.Duration {
	if ticks <= 0 {
		return 0
	}
	secs := ticks / qpcTicks
	rem := ticks % qpcTicks
	return time.Duration(secs)*time.Second + time.Duration(rem)*time.Second/time.Duration(qpcTicks)
}
