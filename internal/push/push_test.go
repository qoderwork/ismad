package push

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"ismad/internal/collector"
	"ismad/internal/config"
	"ismad/internal/spool"
)

func TestBackoffSymmetricAndClamped(t *testing.T) {
	cfg := config.Default()
	cfg.Push.Retry.InitialBackoff = config.DurationOf(1 * time.Second)
	cfg.Push.Retry.MaxBackoff = config.DurationOf(8 * time.Second)
	cfg.Push.Retry.Jitter = 0.2
	p := &Pusher{rng: newTestRNG(7)}

	// Sample many values: they must stay within [0.8, 1.2] * base and never
	// exceed max. One-sided jitter would show up as a mean above base.
	var sum float64
	const n = 2000
	for i := 0; i < n; i++ {
		d := p.backoff(cfg, 1)
		sec := d.Seconds()
		if sec < 0.8 || sec > 1.2 {
			t.Fatalf("backoff out of symmetric range: %v", sec)
		}
		sum += sec
	}
	mean := sum / n
	if math.Abs(mean-1.0) > 0.02 {
		t.Fatalf("backoff mean should be ~1.0 (symmetric), got %.4f", mean)
	}
}

func TestBackoffClampsAtMax(t *testing.T) {
	cfg := config.Default()
	cfg.Push.Retry.InitialBackoff = config.DurationOf(2 * time.Second)
	cfg.Push.Retry.MaxBackoff = config.DurationOf(5 * time.Second)
	cfg.Push.Retry.Jitter = 0
	p := &Pusher{rng: newTestRNG(1)}
	if got := p.backoff(cfg, 10); got != 5*time.Second {
		t.Fatalf("backoff should clamp at max, got %v", got)
	}
}

// Regression: Replay used to be handed SendOnce, which appends to the spool on
// failure. Replaying an entry that fails again therefore wrote a second copy of
// it, doubling the queue on every replay attempt. An outage plus a restart loop
// multiplied the spool with nothing new ever being reported.
func TestReplayDoesNotDuplicateFailedEntry(t *testing.T) {
	dir := t.TempDir()

	cfg := config.Default()
	cfg.Push.Enabled = true
	cfg.Push.Spool.Enabled = true
	cfg.Push.Spool.Dir = dir
	cfg.Push.Spool.ReplayRate = 0
	cfg.NMS.URL = "http://127.0.0.1:1/unreachable" // nothing listens here
	cfg.NMS.Timeout = config.DurationOf(200 * time.Millisecond)
	cfg.Push.Retry.MaxAttempts = 1
	cfg.Push.Retry.InitialBackoff = config.DurationOf(time.Millisecond)

	store := config.NewStore("test.yaml", cfg)
	sp, err := spool.New(cfg.Push.Spool, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	sp.Append(collector.Report{Hostname: "nms1", ComponentName: "node", Status: "RUNNING"})

	linesBefore := countSpoolLines(t, dir)
	if linesBefore != 1 {
		t.Fatalf("precondition: want 1 queued line, got %d", linesBefore)
	}

	p, err := New(store, zap.NewNop(), sp)
	if err != nil {
		t.Fatal(err)
	}
	// Delivery fails; the entry must be kept exactly once.
	_ = p.Replay(context.Background())

	if got := countSpoolLines(t, dir); got != linesBefore {
		t.Fatalf("replay of a failing entry must not duplicate it: lines %d -> %d", linesBefore, got)
	}
}

// countSpoolLines counts non-empty lines across all spool files.
func countSpoolLines(t *testing.T, dir string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if strings.TrimSpace(line) != "" {
				total++
			}
		}
	}
	return total
}
