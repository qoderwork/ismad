package push

import (
	"math"
	"testing"
	"time"

	"ismad/internal/config"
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
