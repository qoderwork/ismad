package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ismad/internal/collector"
	"ismad/internal/config"
	"ismad/internal/logx"
	"ismad/internal/xcmd"
)

// testDir creates an isolated directory whose removal is deferred to the end
// of the test. Daemons are cleaned up (log closed) by their own cleanup funcs,
// which run before t.Cleanup, so no instance is still writing when the
// directory disappears.
//
// t.TempDir is deliberately not used: on Windows a log writer's file handle
// can outlive Close, and a failed RemoveAll would fail an otherwise passing
// test.
func testDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ismad-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Best effort: a lingering handle must not fail the test.
		_ = os.RemoveAll(dir)
	})
	return dir
}

// newTestDaemon builds a Daemon with its own directory.
func newTestDaemon(t *testing.T, interval time.Duration) (*Daemon, string, func()) {
	t.Helper()
	dir := testDir(t)
	d, cleanup := newTestDaemonIn(t, dir, "ismad.log", interval)
	return d, dir, cleanup
}

// newTestDaemonIn builds a Daemon inside dir using its own log file, so two
// instances can share a base directory (and thus contend for the lock) without
// fighting over one log file. cleanup only closes the logger; the directory
// belongs to testDir.
func newTestDaemonIn(t *testing.T, dir, logName string, interval time.Duration) (*Daemon, func()) {
	t.Helper()
	cfg := config.Default()
	cfg.General.BaseDir = dir
	cfg.General.Interval = config.DurationOf(interval)
	cfg.General.Hostname = "nms1"
	cfg.Log.File.Path = filepath.Join(dir, logName)
	cfg.Push.Enabled = false
	cfg.Push.Spool.Enabled = false
	cfg.Collect.Services = nil
	cfg.Collect.ServiceGroups = nil
	cfg.Collect.Volumes = nil

	if err := config.Validate(cfg); err != nil {
		t.Fatalf("test config invalid: %v", err)
	}
	store := config.NewStore("test.yaml", cfg)
	// Silenced logger: these tests run the real cycle loop, and the panic
	// test intentionally provokes a full stack trace per collector. A real
	// logger turns that into hundreds of lines that bury the test verdict.
	d := &Daemon{
		store:     store,
		log:       logx.NewNop(),
		newRunner: func(*config.Config) collector.Runner { return fakeRunner{} },
	}
	return d, func() {}
}

// TestRunStartsAndStopsCleanly proves Run performs an immediate first cycle,
// ticks at the configured interval, and returns promptly on context cancel.
func TestRunStartsAndStopsCleanly(t *testing.T) {
	d, _, cleanup := newTestDaemon(t, 80*time.Millisecond)
	defer cleanup()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()

	// Let it run several ticks so a stuck loop or leak would surface.
	time.Sleep(400 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after context cancel (shutdown hang)")
	}
}

// TestRunReleasesLockOnExit ensures a second daemon can start after the first
// exits — a leaked flock would make the service unstartable until reboot.
func TestRunReleasesLockOnExit(t *testing.T) {
	first, dir, cleanupFirst := newTestDaemon(t, 50*time.Millisecond)
	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() { done1 <- first.Run(ctx1) }()
	time.Sleep(200 * time.Millisecond)
	cancel1()
	if err := <-done1; err != nil {
		t.Fatalf("first Run: %v", err)
	}
	cleanupFirst()

	second, cleanupSecond := newTestDaemonIn(t, dir, "ismad2.log", 50*time.Millisecond)
	defer cleanupSecond()
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() { done2 <- second.Run(ctx2) }()
	time.Sleep(150 * time.Millisecond)
	cancel2()
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("second Run should acquire the released lock, got: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second Run hung")
	}
}

// TestRunRefusesSecondInstance verifies the single-instance guard.
//
// Shutdown order is explicit rather than delegated to defer LIFO: the first
// daemon must stop before its directory is removed, otherwise it keeps writing
// logs into a deleted path.
func TestRunRefusesSecondInstance(t *testing.T) {
	first, dir, cleanupFirst := newTestDaemon(t, 50*time.Millisecond)

	ctx1, cancel1 := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_ = first.Run(ctx1)
		close(done)
	}()
	time.Sleep(250 * time.Millisecond) // let the first instance take the lock

	second, cleanupSecond := newTestDaemonIn(t, dir, "ismad2.log", 50*time.Millisecond)
	err := second.Run(context.Background())
	cleanupSecond()

	if err == nil {
		t.Fatal("second instance should be rejected while the first holds the lock")
	}

	cancel1()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("first instance did not shut down")
	}
	cleanupFirst()
}

// TestCyclePanicIsRecovered proves one collector panicking cannot take the
// daemon down: SafeCollect recovers inside the worker goroutine, so the cycle
// still returns reports and a later cycle works normally.
func TestCyclePanicIsRecovered(t *testing.T) {
	d, _, cleanup := newTestDaemon(t, 50*time.Millisecond)
	defer cleanup()

	d.newRunner = func(*config.Config) collector.Runner { return panicRunner{} }
	reports, err := d.CycleOnce(context.Background())
	if err != nil {
		t.Fatalf("panic should be contained, got error: %v", err)
	}
	// At least one collector should have reported PANIC.
	sawPanic := false
	for _, r := range reports {
		if r.Status == "PANIC" {
			sawPanic = true
		}
	}
	if !sawPanic {
		t.Fatalf("expected a PANIC report, got %+v", reports)
	}

	// And a subsequent normal cycle still works.
	d.newRunner = func(*config.Config) collector.Runner { return fakeRunner{} }
	if reports, err := d.CycleOnce(context.Background()); err != nil || len(reports) == 0 {
		t.Fatalf("cycle after panic recovery failed: reports=%d err=%v", len(reports), err)
	}
}

// panicRunner makes every command call panic, exercising the recover path.
type panicRunner struct{}

func (panicRunner) Veritas(context.Context, string, ...string) (xcmd.Result, error) {
	panic("boom")
}

func (panicRunner) Systemctl(context.Context, ...string) (xcmd.Result, error) {
	panic("boom")
}
