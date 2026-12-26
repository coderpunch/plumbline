//go:build !race

package server

// raceEnabled is true in a test binary with the race detector.
const raceEnabled = false
