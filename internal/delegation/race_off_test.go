//go:build !race

package delegation_test

// raceDetectorEnabled reports whether the test binary was built with the race
// detector. The strict 400 ms performance gate is only asserted in normal
// builds; the race build still runs the concurrency tests.
func raceDetectorEnabled() bool { return false }
