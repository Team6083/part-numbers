//go:build !race

package api_test

// raceEnabled is true when the tests are built with the race detector, which
// slows everything down too much for timing assertions.
const raceEnabled = false
