package testutil

import (
	"slices"
	"testing"
)

// The lp10 binary the e2e sessions run is built the way the test binary is:
// with the race detector under `go test -race`, and coverage-instrumented
// when LP10_COVERDIR is set.
func TestGoBuildArgsFollowTheTestBinary(t *testing.T) {
	t.Setenv("LP10_COVERDIR", "")
	args := goBuildArgs("bin", "pkg")
	if slices.Contains(args, "-race") != raceEnabled {
		t.Errorf("args %q under race=%v", args, raceEnabled)
	}
	if slices.Contains(args, "-cover") || !slices.Equal(args[len(args)-3:], []string{"-o", "bin", "pkg"}) {
		t.Errorf("plain build args = %q", args)
	}
	t.Setenv("LP10_COVERDIR", t.TempDir())
	if args := goBuildArgs("bin", "pkg"); !slices.Contains(args, "-cover") {
		t.Errorf("cover build args = %q", args)
	}
}
