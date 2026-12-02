package svc

import (
	"os"
	"path/filepath"
	"testing"

	"ismad/internal/config"
)

func writeTestFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

// Install writes a config template via yaml.Marshal; it must be readable by
// the loader (Duration/ByteSize custom marshalers round-trip correctly).
func TestRenderedConfigTemplateIsLoadable(t *testing.T) {
	cfg := config.Default()
	cfg.Service.User = "nms"
	data, err := renderConfigTemplate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ismad.yaml")
	if err := writeTestFile(path, data); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.LoadFile(path)
	if err != nil {
		t.Fatalf("generated template cannot be loaded: %v", err)
	}
	if loaded.Service.User != "nms" {
		t.Fatalf("user mismatch: %q", loaded.Service.User)
	}
	if loaded.General.Interval != cfg.General.Interval {
		t.Fatalf("interval mismatch: %v vs %v", loaded.General.Interval, cfg.General.Interval)
	}
}
