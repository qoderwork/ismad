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
