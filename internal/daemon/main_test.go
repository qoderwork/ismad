package daemon

import (
	"testing"

	"go.uber.org/goleak"
)

// TestMain turns goroutine leaks into test failures. This daemon spawns a
// ticker loop, a config watcher, a watchdog and per-cycle push goroutines;
// a leak that only shows up after days in production is exactly what a
// short-lived test can catch.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		// fsnotify keeps a background reader; it exits with the watcher but
		// ordering is not guaranteed at test end.
		goleak.IgnoreTopFunction("github.com/fsnotify/fsnotify.(*inotify).readEvents"),
	)
}
