package config

import (
	"testing"

	"go.uber.org/goleak"
)

// Watch runs a goroutine per config file; a leak here means every reload
// accumulates a watcher. VerifyTestMain makes that a hard failure.
func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m,
		// fsnotify's inotify reader and the SIGHUP notifier goroutine may
		// still be unwinding when the test binary exits.
		goleak.IgnoreTopFunction("github.com/fsnotify/fsnotify.(*inotify).readEvents"),
		goleak.IgnoreTopFunction("os/signal.loop"),
	)
}
