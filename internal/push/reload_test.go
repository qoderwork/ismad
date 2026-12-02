package push

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"go.uber.org/zap"
	"gopkg.in/yaml.v3"

	"ismad/internal/collector"
	"ismad/internal/config"
)

func TestSendOnceUsesReloadedConfig(t *testing.T) {
	var gotA, gotB int32
	srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&gotA, 1)
		w.WriteHeader(200)
	}))
	defer srvA.Close()
	srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&gotB, 1)
		w.WriteHeader(200)
	}))
	defer srvB.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "ismad.yaml")
	cfg := config.Default()
	cfg.NMS.URL = srvA.URL
	cfg.General.BaseDir = dir
	cfg.Push.Spool.Enabled = false
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store := config.NewStore(path, cfg)
	p, err := New(store, zap.NewNop(), nil)
	if err != nil {
		t.Fatal(err)
	}
	report := collector.Report{Hostname: "h1", ComponentName: "node", Status: "RUNNING"}

	if err := p.SendOnce(context.Background(), report); err != nil {
		t.Fatalf("first send: %v", err)
	}
	if atomic.LoadInt32(&gotA) != 1 {
		t.Fatalf("first send did not reach server A: %d", gotA)
	}

	// Reload to point at server B, without recreating the Pusher.
	cfg2 := config.Default()
	cfg2.NMS.URL = srvB.URL
	cfg2.General.BaseDir = dir
	cfg2.Push.Spool.Enabled = false
	data2, err := yaml.Marshal(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data2, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if err := p.SendOnce(context.Background(), report); err != nil {
		t.Fatalf("second send: %v", err)
	}
	if atomic.LoadInt32(&gotB) != 1 {
		t.Fatalf("second send did not reach reloaded server B: %d", gotB)
	}
	if atomic.LoadInt32(&gotA) != 1 {
		t.Fatalf("server A received extra request: %d", gotA)
	}
}
