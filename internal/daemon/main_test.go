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
		// lumberjack's mill goroutine blocks on a channel and only notices
		// Close() on the next write event, so it can outlive the test. It is
		// bounded per writer (logx closes the old writer before replacing it
		// on a path change), not a per-cycle leak.
		goleak.IgnoreAnyFunction("gopkg.in/natefinch/lumberjack%2ev2.(*Logger).millRun"),
	)
}
