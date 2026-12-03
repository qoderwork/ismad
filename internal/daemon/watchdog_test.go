package daemon

import (
	"testing"
	"time"

	"go.uber.org/zap"

	"ismad/internal/config"
)

// An inactive watchdog must never touch sd_notify: pinging outside systemd
// would be a no-op that hides the fact that no protection exists.
func TestWatchdogInactiveWhenDisabled(t *testing.T) {
	w, err := newWatchdog(config.Watchdog{Enabled: false}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if w.active {
		t.Fatal("watchdog should be inactive when disabled")
	}
	w.ping() // must not panic or block
}

// tooSlow guards the arithmetic that prevents a restart loop after a
// hot-reload grows the interval.
func TestWatchdogTooSlow(t *testing.T) {
	w := &watchdog{active: true, period: 60 * time.Second}
	cases := []struct {
		interval time.Duration
		want     bool
	}{
		{10 * time.Second, false}, // 2*10=20 <= 60
		{30 * time.Second, false}, // 2*30=60 <= 60 (exactly fits)
		{31 * time.Second, true},  // 2*31=62 > 60
		{120 * time.Second, true},
	}
	for _, tc := range cases {
		if got := w.tooSlow(tc.interval); got != tc.want {
			t.Errorf("interval %v: got %v want %v", tc.interval, got, tc.want)
		}
	}
}

// A nil or inactive watchdog must be safe to query (Run calls this
// unconditionally on reload).
func TestWatchdogTooSlowNilSafe(t *testing.T) {
	var w *watchdog
	if w.tooSlow(time.Hour) {
		t.Fatal("nil watchdog must report false")
	}
	if (&watchdog{}).tooSlow(time.Hour) {
		t.Fatal("inactive watchdog must report false")
	}
}

// Regression: an operator can flip watchdog.enabled in the config and see a
// successful "config reloaded" line while the heartbeat stays off, because the
// watchdog is built once in Run and WatchdogSec lives in the unit. The reload
// hook must surface that mismatch instead of staying silent.
func TestWatchdogNeedsRestart(t *testing.T) {
	cases := []struct {
		name       string
		w          *watchdog
		configured bool
		want       bool
	}{
		{"nil watchdog, enabled", nil, true, true},
		{"nil watchdog, disabled", nil, false, false},
		{"inactive, enabled", &watchdog{}, true, true},
		{"inactive, disabled", &watchdog{}, false, false},
		{"active, enabled", &watchdog{active: true}, true, false},
		{"active, disabled", &watchdog{active: true}, false, true},
	}
	for _, tc := range cases {
		if got := tc.w.needsRestart(tc.configured); got != tc.want {
			t.Errorf("%s: needsRestart(%v) = %v, want %v", tc.name, tc.configured, got, tc.want)
		}
	}
}
