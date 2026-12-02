package daemon

import (
	"fmt"
	"sync"
	"time"

	"github.com/coreos/go-systemd/v22/daemon"
	"go.uber.org/zap"

	"ismad/internal/config"
)

// watchdog sends WATCHDOG=1 to systemd at half the WatchdogSec interval.
// If it stops (deadlock/stall), systemd restarts the unit.
type watchdog struct {
	stopCh chan struct{}
	once   sync.Once
}

func newWatchdog(cfg config.Watchdog, log *zap.Logger) (*watchdog, error) {
	w := &watchdog{stopCh: make(chan struct{})}
	if !cfg.Enabled {
		return w, nil
	}
	ok, err := daemon.SdNotify(false, daemon.SdNotifyReady)
	if err != nil {
		return nil, fmt.Errorf("sd_notify READY: %w", err)
	}
	if !ok {
		log.Warn("watchdog enabled but NOTIFY_SOCKET is not set")
		return w, nil
	}
	interval := time.Duration(cfg.Interval) / 2
	if interval <= 0 {
		interval = time.Second
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-w.stopCh:
				return
			case <-t.C:
				if _, err := daemon.SdNotify(false, daemon.SdNotifyWatchdog); err != nil {
					log.Warn("sd_notify watchdog failed", zap.Error(err))
				}
			}
		}
	}()
	log.Info("systemd watchdog enabled", zap.Duration("ping", interval))
	return w, nil
}

func (w *watchdog) stop() {
	if w == nil {
		return
	}
	w.once.Do(func() { close(w.stopCh) })
}
