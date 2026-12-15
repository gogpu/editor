//go:build !race

package document

// raceEnabled reports whether the binary was built with the race detector.
// Timing, allocation-count and heap-size thresholds are meaningless under
// -race, so the perf gates assert only when raceEnabled is false.
const raceEnabled = false
