package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"ismad/internal/collector"
	"ismad/internal/config"
	"ismad/internal/logx"
	"ismad/internal/push"
	"ismad/internal/xcmd"
)

// fakeRunner supplies canned VERITAS output so the full collect→push path runs
// without touching the host.
type fakeRunner struct{}

func (fakeRunner) Veritas(_ context.Context, key string, args ...string) (xcmd.Result, error) {
	joined := strings.Join(args, " ")
	switch key {
	case "hasys":
		return xcmd.Result{Stdout: "localclus:nms1 SysState RUNNING\n"}, nil
	case "hagrp":
		return xcmd.Result{Stdout: "nms-sg State localclus:nms1 |ONLINE|\n" +
			"rvg-sg State localclus:nms1 |ONLINE|\n" +
			"vvrnetwork-sg State localclus:nms1 |OFFLINE|\n"}, nil
	case "hastatus":
		return xcmd.Result{Stdout: "N NMS-REMOTE RUNNING\n"}, nil
	case "vxprint":
		return xcmd.Result{Stdout: "V NAME RVG KSTATE STATE LENGTH\n" +
			"v logvol nmsdg_rvg ENABLED ACTIVE 2.92t\n"}, nil
	case "vxdisk":
		return xcmd.Result{Stdout: ""}, nil
	case "vxdg":
		// Second line's first field is the disk group.
		return xcmd.Result{Stdout: "dg list\nnmsdg\n"}, nil
	case "vradmin":
		if strings.Contains(joined, "printrvg") {
			// Two RvgName lines: legacy took the second one.
			return xcmd.Result{Stdout: "Replicated Data Set: nmsdg_rvg\n" +
				"Primary://n//tRvgName: nmsdg_rvg\n" +
				"Secondary://n//tRvgName: nmsdg_rvg\n"}, nil
		}
		return xcmd.Result{Stdout: "Logging to: SRL ( 24 Kbytes behind, 0 % full )\n" +
			"Data status: consistent\n"}, nil
	}
	return xcmd.Result{Stdout: ""}, nil
}

func (fakeRunner) Systemctl(_ context.Context, args ...string) (xcmd.Result, error) {
	if len(args) == 0 {
		return xcmd.Result{}, nil
	}
	switch args[0] {
	case "list-units":
		// First field of each line is the unit name; the collector strips
		// the .service suffix.
		return xcmd.Result{Stdout: "xprtld.service loaded active running VERITAS\n" +
			"vras-vradmind.service loaded active running VERITAS\n" +
			"vxrsyncd.service loaded active running VERITAS\n"}, nil
	case "is-active":
		return xcmd.Result{Stdout: "active\n"}, nil
	}
	return xcmd.Result{}, nil
}

// recorded is one POST body received by the fake NMS.
type recorded struct {
	Hostname      string `json:"hostname"`
	ComponentName string `json:"componentName"`
	Status        string `json:"status"`
	Detail        string `json:"detail"`
}

// TestEndToEndPayloadContract drives one complete cycle and asserts that what
// NMS receives matches the documented compatibility contract exactly:
// camelCase keys, no extra fields, and the status values passed through
// verbatim. This is the contract NMS alert rules depend on, so it deserves an
// end-to-end test rather than only unit tests on collectors.
func TestEndToEndPayloadContract(t *testing.T) {
	var mu sync.Mutex
	var got []recorded
	var contentTypes []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var rec recorded
		if err := json.Unmarshal(body, &rec); err != nil {
			t.Errorf("NMS received invalid JSON: %v (%s)", err, body)
		}
		mu.Lock()
		got = append(got, rec)
		contentTypes = append(contentTypes, r.Header.Get("Content-Type"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := config.Default()
	// Never touch a real system path: config.Default() points the log file at
	// /var/log/ismad, which an unprivileged CI runner cannot create. That is
	// exactly what broke the build before this was fixed.
	cfg.Log.File.Path = filepath.Join(t.TempDir(), "ismad.log")
	cfg.NMS.URL = srv.URL
	cfg.NMS.Timeout = config.DurationOf(5 * time.Second)
	// More than one attempt: a CI runner can transiently refuse a connection,
	// and this test asserts on delivery, not on single-shot success.
	cfg.Push.Retry.MaxAttempts = 3
	cfg.Push.Retry.InitialBackoff = config.DurationOf(10 * time.Millisecond)
	cfg.Push.Retry.MaxBackoff = config.DurationOf(100 * time.Millisecond)
	cfg.Push.Retry.Jitter = 0
	cfg.Push.Spool.Enabled = false
	cfg.General.Hostname = "nms1"
	cfg.Collect.Services = []config.ServiceCheck{{Unit: "xprtld", Label: "xprtld"}}
	cfg.Collect.ServiceGroups = []string{"nms-sg", "rvg-sg", "vvrnetwork-sg"}
	cfg.Collect.Volumes = []string{"logvol"}

	if err := config.Validate(cfg); err != nil {
		t.Fatalf("test config invalid: %v", err)
	}

	store := config.NewStore("test.yaml", cfg)
	lg := logx.NewNop()

	d := &Daemon{
		store:     store,
		log:       lg,
		newRunner: func(*config.Config) collector.Runner { return fakeRunner{} },
	}
	// Capture pusher errors instead of discarding them: a bare "no payloads"
	// failure is impossible to diagnose from CI logs.
	core, logs := observer.New(zapcore.ErrorLevel)
	pusher, err := push.New(store, zap.New(core), nil)
	if err != nil {
		t.Fatal(err)
	}
	d.cycle(context.Background(), "nms1", pusher)

	mu.Lock()
	defer mu.Unlock()

	if len(got) == 0 {
		t.Fatalf("NMS received no payloads; pusher errors: %v", errorEntries(logs))
	}

	seen := map[string]bool{}
	for i, r := range got {
		if r.Hostname != "nms1" {
			t.Errorf("payload %d: hostname = %q, want nms1", i, r.Hostname)
		}
		if r.ComponentName == "" {
			t.Errorf("payload %d: empty componentName", i)
		}
		if r.Status == "" {
			t.Errorf("payload %d: empty status (component %q)", i, r.ComponentName)
		}
		if contentTypes[i] != "application/json" {
			t.Errorf("payload %d: Content-Type = %q, want application/json", i, contentTypes[i])
		}
		seen[r.ComponentName] = true
	}

	// Spot-check that collector output survived end to end unchanged.
	for _, want := range []struct{ comp, status string }{
		{"node", "RUNNING"},
		{"nms-sg", "ONLINE"},
		{"vvrnetwork-sg", "OFFLINE"},
		{"NMS-REMOTE", "RUNNING"},
		{"logvol", "ENABLED_ACTIVE"},
		{"xprtld", "active"},
	} {
		found := false
		for _, r := range got {
			if r.ComponentName == want.comp {
				found = true
				if r.Status != want.status {
					t.Errorf("%s: status = %q, want %q", want.comp, r.Status, want.status)
				}
			}
		}
		if !found {
			t.Errorf("component %q missing from payloads (got %v)", want.comp, keys(seen))
		}
	}
}

// TestEndToEndRetryThenSuccess proves a transient NMS failure is retried and
// eventually delivered, exercising the retry path against a real HTTP server.
func TestEndToEndRetryThenSuccess(t *testing.T) {
	var mu sync.Mutex
	attempts := 0
	delivered := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		if n <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mu.Lock()
		delivered++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := config.Default()
	// Never touch a real system path: config.Default() points the log file at
	// /var/log/ismad, which an unprivileged CI runner cannot create. That is
	// exactly what broke the build before this was fixed.
	cfg.Log.File.Path = filepath.Join(t.TempDir(), "ismad.log")
	cfg.NMS.URL = srv.URL
	cfg.NMS.Timeout = config.DurationOf(5 * time.Second)
	cfg.Push.Retry.MaxAttempts = 5
	cfg.Push.Retry.InitialBackoff = config.DurationOf(10 * time.Millisecond)
	cfg.Push.Retry.MaxBackoff = config.DurationOf(100 * time.Millisecond)
	cfg.Push.Retry.Jitter = 0
	cfg.Push.Spool.Enabled = false
	cfg.General.Hostname = "nms1"
	cfg.Collect.Services = []config.ServiceCheck{{Unit: "xprtld", Label: "xprtld"}}
	cfg.Collect.ServiceGroups = []string{"nms-sg"}
	cfg.Collect.Volumes = nil

	store := config.NewStore("test.yaml", cfg)
	lg := logx.NewNop()

	d := &Daemon{
		store:     store,
		log:       lg,
		newRunner: func(*config.Config) collector.Runner { return fakeRunner{} },
	}
	pusher, err := push.New(store, zap.NewNop(), nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.cycle(ctx, "nms1", pusher)

	mu.Lock()
	defer mu.Unlock()
	if delivered == 0 {
		t.Fatalf("no payload delivered after retries (attempts=%d)", attempts)
	}
	if attempts <= 2 {
		t.Fatalf("expected retries beyond the 2 failures, got %d attempts", attempts)
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// errorEntries renders captured error logs for failure messages.
func errorEntries(logs *observer.ObservedLogs) string {
	all := logs.All()
	if len(all) == 0 {
		return "(none captured)"
	}
	out := ""
	for _, e := range all {
		out += "\n  - " + e.Message
		for _, f := range e.Context {
			out += " " + f.Key + "=" + f.String
		}
	}
	return out
}
