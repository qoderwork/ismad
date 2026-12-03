package daemon

import (
	"fmt"
	"sync"
	"time"

	"github.com/coreos/go-systemd/v22/daemon"
	"go.uber.org/zap"

	"ismad/internal/config"
)

// watchdog reports business health to systemd via sd_notify.
//
// Crucially it does NOT run its own ticker: the daemon calls ping() only after
// a cycle has actually completed. A ticker would keep reporting "alive" even
// when the collection loop is wedged on a hung sudo command — which is exactly
// the failure the watchdog exists to catch.
type watchdog struct {
	log    *zap.Logger
	active bool
	// period is the unit's WatchdogSec, kept so the daemon can warn when a
	// hot-reloaded interval grows too close to it.
	period time.Duration

	mu        sync.Mutex
	lastPing  time.Time
	failCount int
}

func newWatchdog(cfg config.Watchdog, log *zap.Logger) (*watchdog, error) {
	w := &watchdog{log: log}
	if !cfg.Enabled {
		return w, nil
	}
	// Tell systemd startup finished; without this the unit stays in
	// "activating" until TimeoutStartSec.
	ok, err := daemon.SdNotify(false, daemon.SdNotifyReady)
	if err != nil {
		return nil, fmt.Errorf("sd_notify READY: %w", err)
	}
	if !ok {
		log.Warn("watchdog enabled but NOTIFY_SOCKET is not set; heartbeat disabled")
		return w, nil
	}
	// Confirm systemd actually configured a watchdog (WATCHDOG_USEC). Without
	// this check, pings are silently ignored and operators would believe they
	// have protection they do not.
	period, err := daemon.SdWatchdogEnabled(false)
	if err != nil {
		return nil, fmt.Errorf("sd_watchdog_enabled: %w", err)
	}
	if period == 0 {
		log.Warn("watchdog enabled but the unit has no WatchdogSec=; heartbeat disabled")
		return w, nil
	}
	w.active = true
	w.period = period
	log.Info("systemd watchdog enabled", zap.Duration("watchdog_sec", period))
	return w, nil
}

// isActive reports whether the heartbeat is actually running. Nil-safe: the
// reload hook is registered before the watchdog is constructed.
func (w *watchdog) isActive() bool {
	return w != nil && w.active
}

// needsRestart reports whether the configured setting disagrees with the
// running heartbeat. Only a restart (plus a regenerated unit) can reconcile
// them, so the reload hook uses this to warn instead of silently ignoring the
// change.
func (w *watchdog) needsRestart(configured bool) bool {
	return configured != w.isActive()
}

// ping reports a completed cycle. Cheap and non-blocking; errors are logged at
// a reduced rate so a broken NOTIFY_SOCKET cannot flood the journal.
func (w *watchdog) ping() {
	if w == nil || !w.active {
		return
	}
	w.mu.Lock()
	w.lastPing = time.Now()
	w.mu.Unlock()

	if _, err := daemon.SdNotify(false, daemon.SdNotifyWatchdog); err != nil {
		w.mu.Lock()
		w.failCount++
		n := w.failCount
		w.mu.Unlock()
		// Log the first failure, then every 20th, so a persistent failure is
		// visible without one line per cycle.
		if n == 1 || n%20 == 0 {
			w.log.Warn("sd_notify WATCHDOG failed",
				zap.Error(err), zap.Int("consecutive_failures", n))
		}
		return
	}
	w.mu.Lock()
	w.failCount = 0
	w.mu.Unlock()
}

// tooSlow reports whether a cycle interval leaves too little margin under
// WatchdogSec. Two cycles must fit inside the window so a single slow cycle
// does not trigger a restart.
func (w *watchdog) tooSlow(interval time.Duration) bool {
	if w == nil || !w.active {
		return false
	}
	return interval*2 > w.period
}
