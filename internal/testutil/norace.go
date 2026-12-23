//go:build !race

package testutil

// raceEnabled reports that this test binary runs under the race detector.
const raceEnabled = false
