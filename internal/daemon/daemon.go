// Package daemon orchestrates detection cycles: single-instance lock,
// scheduled ticks, a bounded worker pool, graceful shutdown and sd_notify.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"go.uber.org/zap"

	"ismad/internal/collector"
	"ismad/internal/config"
	"ismad/internal/logx"
	"ismad/internal/push"
	"ismad/internal/spool"
	"ismad/internal/xcmd"
)

// Daemon holds long-lived resources. It is created once per process.
type Daemon struct {
	store *config.Store
	log   *logx.Logger
	// newRunner builds the command runner for a cycle. Overridable so tests can
	// drive the full collect→push path with canned command output instead of
	// shelling out to VERITAS binaries.
	newRunner func(*config.Config) collector.Runner
	// watchdog, when non-nil and active, is pinged after every completed cycle.
	watchdog *watchdog
	// lastFailed is the push-failure count of the previous cycle. It is only
	// read to detect the moment the NMS becomes reachable again, which is when
	// queued reports are worth replaying. Cycles run one at a time, so no
	// synchronisation is needed.
	lastFailed int
}

func New(store *config.Store, log *logx.Logger) *Daemon {
	return &Daemon{
		store: store,
		log:   log,
		newRunner: func(c *config.Config) collector.Runner {
			return xcmd.New(c)
		},
	}
}

// Run blocks until SIGTERM/SIGINT or a fatal error.
func (d *Daemon) Run(ctx context.Context) error {
	cfg := d.store.Load()
	if err := ensureDirs(cfg); err != nil {
		return err
	}

	lock, err := acquireLock(filepath.Join(cfg.General.BaseDir, "ismad.lock"))
	if err != nil {
		return fmt.Errorf("acquire single-instance lock: %w", err)
	}
	defer lock.release()

	sp, err := spool.New(cfg.Push.Spool, d.log.L())
	if err != nil {
		return fmt.Errorf("init spool: %w", err)
	}

	// Reload hook: log and spool settings hot-update on every successful
	// config swap. push.Pusher reads the Store directly on every send, so NMS
	// URL / retry changes need no explicit hook.
	d.store.Subscribe(func(c *config.Config) {
		if err := d.log.Reload(c); err != nil {
			d.log.L().Error("apply new log config failed", zap.Error(err))
		}
		if err := sp.Update(c.Push.Spool); err != nil {
			d.log.L().Error("apply new spool config failed", zap.Error(err))
		}
		d.log.L().Info("config reloaded",
			zap.String("interval", c.General.Interval.String()),
			zap.String("log_level", c.Log.Level),
			zap.Bool("spool", c.Push.Spool.Enabled))

		// The watchdog is constructed once in Run and its WatchdogSec lives in
		// the systemd unit, so a hot reload can never turn it on or off.
		// Without this warning an operator flips enabled: true, sees a
		// successful "config reloaded" line, and believes the service is
		// protected when it is not.
		if d.watchdog.needsRestart(c.Watchdog.Enabled) {
			d.log.L().Warn("watchdog.enabled changed but needs a service restart and a regenerated unit to take effect",
				zap.Bool("configured", c.Watchdog.Enabled),
				zap.Bool("active", d.watchdog.isActive()))
		}
	})

	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	go func() {
		if err := d.store.Watch(watchCtx, func(err error) {
			d.log.L().Warn("config reload rejected", zap.Error(err))
		}); err != nil {
			d.log.L().Warn("config watcher stopped", zap.Error(err))
		}
	}()

	pusher, err := push.New(d.store, d.log.L(), sp)
	if err != nil {
		return fmt.Errorf("init pusher: %w", err)
	}
	if cfg.Push.Spool.Enabled {
		if err := pusher.Replay(ctx); err != nil {
			d.log.L().Warn("spool replay failed", zap.Error(err))
		}
	}

	wd, err := newWatchdog(cfg.Watchdog, d.log.L())
	if err != nil {
		return err
	}
	d.watchdog = wd

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	host := hostname(cfg)
	interval := time.Duration(cfg.General.Interval)
	d.log.L().Info("ismad started",
		zap.String("hostname", host),
		zap.Duration("interval", interval),
		zap.Bool("push", cfg.Push.Enabled),
		zap.Bool("spool", cfg.Push.Spool.Enabled))

	// Run the first cycle immediately, then tick. Cycle duration is measured
	// against the *current* snapshot; a reload takes effect next cycle.
	d.safeCycle(sigCtx, host, pusher)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-sigCtx.Done():
			d.log.L().Info("ismad shutting down")
			d.log.Sync()
			return nil
		case <-ticker.C:
			cur := d.store.Load()
			newInterval := time.Duration(cur.General.Interval)
			if newInterval != interval {
				interval = newInterval
				ticker.Reset(interval)
				d.log.L().Info("detection interval updated", zap.Duration("interval", interval))
				if d.watchdog.tooSlow(interval) {
					d.log.L().Warn("interval now leaves too little margin under WatchdogSec;"+
						" systemd may restart the service — reinstall the unit to regenerate it",
						zap.Duration("interval", interval),
						zap.Duration("watchdog_sec", d.watchdog.period))
				}
			}
			d.safeCycle(sigCtx, host, pusher)
		}
	}
}

// safeCycle guarantees a panic in the cycle loop cannot kill the daemon.
func (d *Daemon) safeCycle(ctx context.Context, host string, pusher *push.Pusher) {
	defer func() {
		if r := recover(); r != nil {
			d.log.L().Error("cycle panicked",
				zap.Any("panic", r),
				zap.String("stack", string(debug.Stack())),
			)
		}
		// Ping only after the cycle returns — including after a recovered
		// panic, because the daemon is still able to make progress. A cycle
		// that hangs never reaches this point, which is the whole point.
		d.watchdog.ping()
	}()
	d.cycle(ctx, host, pusher)
}

func (d *Daemon) cycle(ctx context.Context, host string, pusher *push.Pusher) {
	cfg := d.store.Load() // immutable snapshot for this whole cycle
	start := time.Now()
	log := d.log.L()

	// Fixed markers make it easy to slice one cycle's logs out of a long run
	// (grep between start/end), mirroring the legacy script's delimiters.
	log.Info("========== Infoscale status report start ==========")
	defer log.Info("========== Infoscale status report end ==========")

	reports := collectAll(ctx, cfg, host, d.log, d.newRunner)

	// Bound push concurrency with the same worker_pool setting. Unbounded
	// goroutines per report would hammer a recovering NMS and defeat retry.
	pushConcurrency := cfg.Collect.WorkerPool
	if pushConcurrency < 1 {
		pushConcurrency = 4
	}
	sem := make(chan struct{}, pushConcurrency)
	wg := &sync.WaitGroup{}
	sent, failed := 0, 0
	var mu sync.Mutex
pushLoop:
	for _, r := range reports {
		select {
		case <-ctx.Done():
			break pushLoop
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(r collector.Report) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := pusher.SendOnce(ctx, r); err != nil {
				mu.Lock()
				failed++
				mu.Unlock()
			} else {
				mu.Lock()
				sent++
				mu.Unlock()
			}
		}(r)
	}
	wg.Wait()

	log.Info("cycle completed",
		zap.Int("collected", len(reports)),
		zap.Int("sent", sent),
		zap.Int("failed", failed),
		zap.Duration("elapsed", time.Since(start)),
		zap.Error(d.store.LastError()),
	)

	// Replay queued reports the moment the NMS becomes reachable again.
	//
	// Replay used to run only at startup, which meant a network outage that
	// recovered while the daemon kept running was never compensated: the spool
	// accumulated for days and only drained on the next restart — something no
	// operator does just to flush a queue.
	//
	// The failure→success transition is the trigger, so a healthy daemon never
	// pays the cost of scanning the spool. Replay pushes the freshest entry per
	// component, which is what the NMS can actually consume: it keeps one
	// current status per component and raises an alarm only when that status
	// changes, so replaying stale history would fire bogus alarms for
	// conditions that ended long ago.
	prevFailed := d.lastFailed
	d.lastFailed = failed
	if cfg.Push.Spool.Enabled && prevFailed > 0 && failed == 0 && sent > 0 {
		log.Info("nms reachable again; replaying queued reports",
			zap.Int("previous_cycle_failed", prevFailed))
		if err := pusher.Replay(ctx); err != nil {
			log.Warn("spool replay failed", zap.Error(err))
		}
	}
}

// collectAll runs collectors through a bounded worker pool. Results are
// returned in a deterministic order (collector name, then emission order).
func collectAll(ctx context.Context, cfg *config.Config, host string, lg *logx.Logger, newRunner func(*config.Config) collector.Runner) []collector.Report {
	items := collector.All()
	poolSize := cfg.Collect.WorkerPool
	if poolSize < 1 {
		poolSize = 4
	}
	queueSize := cfg.Collect.QueueSize
	if queueSize < len(items) {
		queueSize = len(items)
	}
	if queueSize < 1 {
		queueSize = 1
	}

	type job struct {
		idx int
		c   collector.Collector
	}
	jobs := make(chan job, queueSize)
	results := make([][]collector.Report, len(items))

	var wg sync.WaitGroup
	for i := 0; i < poolSize; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				env := &collector.Env{
					Cfg:      cfg,
					Hostname: host,
					Runner:   newRunner(cfg),
					Log:      lg.L(),
				}
				results[j.idx] = collector.SafeCollect(ctx, j.c, env)
			}
		}()
	}
	for i, c := range items {
		jobs <- job{idx: i, c: c}
	}
	close(jobs)
	wg.Wait()

	var out []collector.Report
	for _, group := range results {
		out = append(out, group...)
	}
	return out
}

func hostname(cfg *config.Config) string {
	if cfg.General.Hostname != "" {
		return shortName(cfg.General.Hostname)
	}
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return shortName(h)
}

// shortName mirrors `hostname -s`: everything before the first dot. Applied to
// the configured override too, so both paths produce identical component keys
// (NMS matches on hostname, so "nms1.example.com" vs "nms1" would split state).
func shortName(h string) string {
	for j := 0; j < len(h); j++ {
		if h[j] == '.' {
			return h[:j]
		}
	}
	return h
}

func ensureDirs(cfg *config.Config) error {
	for _, dir := range []string{cfg.General.BaseDir, filepath.Dir(cfg.Log.File.Path)} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create dir %s: %w", dir, err)
		}
	}
	return nil
}

// CycleOnce runs a single cycle without the scheduler (used by `ismad once`
// and for debugging). It deliberately does NOT create runtime directories:
// collection is read-only and must work even before `ismad install` has set
// up /var/lib/ismad (e.g. when run as an unprivileged user from /tmp).
func (d *Daemon) CycleOnce(ctx context.Context) ([]collector.Report, error) {
	cfg := d.store.Load()
	return collectAll(ctx, cfg, hostname(cfg), d.log, d.newRunner), nil
}

var errLockHeld = errors.New("another ismad instance is running")
