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
// Implemented by hand rather than with goleak.VerifyTestMain for two reasons
// learned the hard way:
//
//  1. A loaded CI runner unwinds the last goroutines noticeably later than a
//     fast developer machine, so judging leaks immediately after m.Run()
//     produced a red build that never reproduced locally (20 sequential runs
//     on 2 CPUs with -race). A short grace period removes that sensitivity.
//  2. When goleak reports, the message must survive CI log capture, so it is
//     written to stdout and stderr both.
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 {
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
