package xcmd

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"ismad/internal/config"
)

// TestHelperProcess is not a real test: it is re-executed as a child process
// so timeout/kill behaviour can be verified on every platform without relying
// on /bin/sleep. Guarded by XCMD_HELPER.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("XCMD_HELPER") != "1" {
		return
	}
	switch os.Getenv("XCMD_MODE") {
	case "sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)
	case "echo":
		fmt.Print("hello")
		os.Exit(0)
	case "fail":
		os.Exit(3)
	}
	os.Exit(0)
}

func testCfg() *config.Config {
	c := config.Default()
	c.Collect.CommandTimeout = config.DurationOf(2 * time.Second)
	return c
}

// raw runs the test binary as a child WITHOUT the sudo prefix. run() always
// injects "sudo -n", which the test binary would reject as an unknown flag.
func raw(t *testing.T, ctx context.Context, c *config.Config, args ...string) Result {
	t.Helper()
	r := New(c)
	bin := os.Args[0]
	argv := append([]string{"-test.run=TestHelperProcess", "--"}, args...)
	res, err := r.runDirect(ctx, bin, argv...)
	if err != nil {
		t.Fatalf("runDirect: %v", err)
	}
	return res
}

func setEnv(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("XCMD_HELPER", "1")
	t.Setenv("XCMD_MODE", mode)
}

func TestVeritasUnknownKeyFails(t *testing.T) {
	r := New(testCfg())
	if _, err := r.Veritas(context.Background(), "nope"); err == nil {
		t.Fatal("expected error for unknown command key")
	}
}

func TestVeritasEmptyPathFails(t *testing.T) {
	c := testCfg()
	c.Collect.Commands.Hasys = ""
	r := New(c)
	if _, err := r.Veritas(context.Background(), "hasys"); err == nil {
		t.Fatal("expected error for empty command path")
	}
}

// TestTimeoutKillsChild proves the hard timeout fires and the child is killed
// rather than left running until it finishes on its own.
func TestTimeoutKillsChild(t *testing.T) {
	setEnv(t, "sleep")
	c := testCfg()
	c.Collect.CommandTimeout = config.DurationOf(300 * time.Millisecond)
	start := time.Now()
	res := raw(t, context.Background(), c)
	elapsed := time.Since(start)
	if elapsed > 5*time.Second {
		t.Fatalf("timeout not enforced: took %v", elapsed)
	}
	if !res.TimedOut() {
		t.Fatalf("expected TimedOut, got err=%v exit=%d", res.Err, res.ExitCode)
	}
}

func TestContextCancelPropagates(t *testing.T) {
	setEnv(t, "sleep")
	c := testCfg()
	c.Collect.CommandTimeout = config.DurationOf(10 * time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	res := raw(t, ctx, c)
	if time.Since(start) > 5*time.Second {
		t.Fatal("context cancellation not honored")
	}
	if res.Err == nil {
		t.Fatal("expected error after cancel")
	}
}

func TestResultCapturesStdout(t *testing.T) {
	setEnv(t, "echo")
	res := raw(t, context.Background(), testCfg())
	if res.ExitCode != 0 {
		t.Fatalf("exit code %d", res.ExitCode)
	}
	if res.Stdout != "hello" {
		t.Fatalf("stdout = %q", res.Stdout)
	}
}

func TestNonZeroExitCaptured(t *testing.T) {
	setEnv(t, "fail")
	res := raw(t, context.Background(), testCfg())
	if res.ExitCode != 3 {
		t.Fatalf("exit code = %d, want 3", res.ExitCode)
	}
	if res.Err == nil {
		t.Fatal("expected error for non-zero exit")
	}
}
