package daemon

import (
	"fmt"
	"sync"
	"time"

	"github.com/coreos/go-systemd/v22/daemon"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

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
	// lifeline is set when the unit demands a heartbeat but the config says
	// disabled. See newWatchdog.
	lifeline bool
	// period is the unit's WatchdogSec, kept so the daemon can warn when a
	// hot-reloaded interval grows too close to it.
	period time.Duration

	mu        sync.Mutex
	lastPing  time.Time
	failCount int
}

// watchdogPlan is the decision half of newWatchdog, kept pure so all four
// config/unit combinations are testable without a systemd environment.
type watchdogPlan struct {
	active   bool
	lifeline bool
	// note is the log message to emit, empty when nothing needs saying.
	note  string
	level zapcore.Level
}

// planWatchdog decides what to do given the config flag and the unit's
// WatchdogSec (0 = the unit does not ask for heartbeats).
//
//	config on,  unit on   -> heartbeat active, consistent
//	config on,  unit off  -> no heartbeat, warn (needs `ismad install`)
//	config off, unit on   -> LIFELINE: keep pinging, or systemd kills the
//	                         service every WatchdogSec and Restart=always turns
//	                         that into an endless restart loop
//	config off, unit off  -> nothing to do
//
// The lifeline case is why "just set enabled: false" does not disable a running
// watchdog: verified on RHEL 9.8 that a Type=simple unit with WatchdogSec=5 and
// no pings is killed with "Watchdog timeout" within seconds.
func planWatchdog(enabled bool, period time.Duration) watchdogPlan {
	switch {
	case enabled && period > 0:
		return watchdogPlan{active: true, level: zapcore.InfoLevel,
			note: "systemd watchdog enabled"}
	case enabled && period == 0:
		return watchdogPlan{level: zapcore.WarnLevel,
			note: "watchdog enabled but the unit has no WatchdogSec=; heartbeat disabled. " +
				"Re-run `ismad install` to regenerate the unit"}
	case !enabled && period > 0:
		return watchdogPlan{active: true, lifeline: true, level: zapcore.WarnLevel,
			note: "unit requires WatchdogSec but watchdog.enabled is false; sending lifeline pings " +
				"to avoid a restart loop. Re-run `ismad install` to regenerate the unit without WatchdogSec"}
	default:
		return watchdogPlan{}
	}
}

func newWatchdog(cfg config.Watchdog, log *zap.Logger) (*watchdog, error) {
	w := &watchdog{log: log}

	period, err := daemon.SdWatchdogEnabled(false)
	if err != nil {
		return nil, fmt.Errorf("sd_watchdog_enabled: %w", err)
	}

	plan := planWatchdog(cfg.Enabled, period)
	if !plan.active {
		if plan.note != "" {
			log.Warn(plan.note)
		}
		return w, nil
	}

	w.active = true
	w.lifeline = plan.lifeline
	w.period = period

	// WATCHDOG_USEC can be set while NOTIFY_SOCKET is missing (a unit with
	// WatchdogSec= but no NotifyAccess=). Without the socket every ping fails,
	// so verify deliverability before promising a working heartbeat.
	ok, err := daemon.SdNotify(false, daemon.SdNotifyReady)
	if err != nil {
		return nil, fmt.Errorf("sd_notify READY: %w", err)
	}
	if !ok {
		log.Warn("WATCHDOG_USEC is set but NOTIFY_SOCKET is unusable; cannot send heartbeats. " +
			"Ensure the unit sets NotifyAccess=main")
		w.active = false
		w.lifeline = false
		w.period = 0
		return w, nil
	}

	if w.lifeline {
		log.Warn("watchdog heartbeat running in lifeline mode (config says disabled)",
			zap.Duration("watchdog_sec", period))
	} else {
		log.Info(plan.note, zap.Duration("watchdog_sec", period))
	}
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
