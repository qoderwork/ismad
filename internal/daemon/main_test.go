package daemon

import (
	"fmt"
	"os"
	"testing"
	"time"

	"go.uber.org/goleak"
)

// leakOptions lists goroutines that legitimately outlive a test. Everything
// else must be gone, otherwise the daemon is leaking per-cycle work.
func leakOptions() []goleak.Option {
	return []goleak.Option{
		// fsnotify keeps a background reader; it exits with the watcher but the
		// ordering is not guaranteed at test end.
		goleak.IgnoreTopFunction("github.com/fsnotify/fsnotify.(*inotify).readEvents"),
		// lumberjack's mill goroutine blocks on a channel and only notices
		// Close() on the next write event, so it can outlive the test. It is
		// bounded per writer (logx closes the old writer before replacing it on
		// a path change), not a per-cycle leak.
		goleak.IgnoreAnyFunction("gopkg.in/natefinch/lumberjack%2ev2.(*Logger).millRun"),
		// signal.NotifyContext (used by Run) installs a process-wide handler
		// goroutine that lives until exit. It only appears on Unix: Windows
		// uses a different signal implementation, which is why this was green
		// locally but red in CI.
		goleak.IgnoreTopFunction("os/signal.loop"),
		goleak.IgnoreTopFunction("os/signal.signal_recv"),
		// The end-to-end tests drive a real Pusher against httptest, so http
		// server and connection goroutines can still be unwinding at test end.
		goleak.IgnoreAnyFunction("net/http.(*persistConn).readLoop"),
		goleak.IgnoreAnyFunction("net/http.(*persistConn).writeLoop"),
		goleak.IgnoreAnyFunction("net/http.(*Server).Serve"),
		goleak.IgnoreAnyFunction("net/http.(*Server).serve"),
		goleak.IgnoreTopFunction("internal/poll.runtime_pollWait"),
	}
}

// TestMain turns goroutine leaks into test failures.
//
// Implemented by hand rather than with goleak.VerifyTestMain for two reasons:
//
//  1. A short grace period can be applied before judging leaks. Goroutine
//     teardown is not synchronous with the test function returning, and on a
//     loaded machine the gap widens.
//  2. The report is written to stdout and stderr both, so it survives CI log
//     handling either way.
//
// Be aware of the history: this shape was introduced while chasing a red CI
// build that turned out to be a permissions problem in an unrelated test
// (mkdir /var/log/ismad as a non-root runner). Neither the grace period nor
// the dual-stream output was the fix — the fix was pointing that test at
// t.TempDir(). Everything here is defensive hardening, not a cure for a
// diagnosed leak.
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
		// Defensive only: gives a slow machine time to unwind, so an
		// unrelated goroutine cannot make a passing test look leaky.
		time.Sleep(200 * time.Millisecond)
		if err := goleak.Find(leakOptions()...); err != nil {
			msg := fmt.Sprintf("\n========== GOLEAK FAILURE ==========\n%v\n", err)
			fmt.Fprint(os.Stderr, msg)
			fmt.Print(msg)
			code = 1
		}
	} else {
		// A failing test always prints "--- FAIL: <name>". Seeing this marker
		// without one means the failure came from somewhere else entirely, and
		// that distinction is what makes a red CI run diagnosable.
		fmt.Printf("\n========== TESTMAIN: m.Run() returned %d ==========\n", code)
	}
	os.Exit(code)
}
