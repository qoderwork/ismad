// Package collector implements the read-only status collectors that mirror the
// legacy report_infoscale_status.sh. Collectors never make health decisions for
// most components: they report the raw status string to NMS, which decides.
// The only exception is VVR, whose threshold judgement stays local for
// backward compatibility.
package collector

import (
	"context"
	"fmt"
	"runtime/debug"
	"sort"
	"sync"

	"go.uber.org/zap"

	"ismad/internal/config"
	"ismad/internal/xcmd"
)

// Report is the exact payload accepted by NMS /api/reportHAStatus.
// Field names are intentionally camelCase to match the legacy script.
type Report struct {
	Hostname      string `json:"hostname"`
	ComponentName string `json:"componentName"`
	Status        string `json:"status"`
	Detail        string `json:"detail,omitempty"`
}

// Runner is the subset of command execution collectors depend on. Declaring
// it as an interface (rather than *xcmd.Runner) lets tests inject canned
// command output and verify parsing without shelling out.
type Runner interface {
	Veritas(ctx context.Context, key string, args ...string) (xcmd.Result, error)
	Systemctl(ctx context.Context, args ...string) (xcmd.Result, error)
}

// Env is the per-cycle environment handed to collectors. It carries the
// immutable config snapshot so a reload mid-cycle cannot change behaviour.
type Env struct {
	Cfg      *config.Config
	Hostname string
	Runner   Runner
	Log      *zap.Logger
}

// Collector produces zero or more reports.
type Collector interface {
	Name() string
	Collect(ctx context.Context, env *Env) []Report
}

// registry is a process-wide set of collectors. Registration happens once in
// init(); reading is safe concurrently.
var registry = struct {
	mu    sync.RWMutex
	items map[string]Collector
}{items: make(map[string]Collector)}

// Register adds a collector. Duplicate names are rejected.
func Register(c Collector) error {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if _, ok := registry.items[c.Name()]; ok {
		return fmt.Errorf("collector %q already registered", c.Name())
	}
	registry.items[c.Name()] = c
	return nil
}

// MustRegister is Register that panics on error (used from init only).
func MustRegister(c Collector) {
	if err := Register(c); err != nil {
		panic(err)
	}
}

// All returns a sorted snapshot of registered collectors.
func All() []Collector {
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	out := make([]Collector, 0, len(registry.items))
	for _, c := range registry.items {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// SafeCollect wraps a collector so a panic in one collector cannot kill the
// daemon or skip the others. It returns a synthetic UNKNOWN report so NMS sees
// an explicit degraded signal rather than a silent gap.
func SafeCollect(ctx context.Context, c Collector, env *Env) (reports []Report) {
	defer func() {
		if r := recover(); r != nil {
			env.Log.Error("collector panicked",
				zap.String("collector", c.Name()),
				zap.Any("panic", r),
				zap.String("stack", string(debug.Stack())),
			)
			reports = append(reports, Report{
				Hostname:      env.Hostname,
				ComponentName: "collector_" + c.Name(),
				Status:        "PANIC",
				Detail:        fmt.Sprintf("%v", r),
			})
		}
	}()
	return c.Collect(ctx, env)
}
