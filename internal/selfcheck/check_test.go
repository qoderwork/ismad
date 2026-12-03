package selfcheck

import (
	"os"
	"path/filepath"
	"testing"

	"ismad/internal/config"
)

// touch creates a placeholder file so a path check can pass without the real
// VERITAS binaries being installed.
func touch(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The optional troubleshooting tools (vxstat, iotop) are granted in sudoers but
// must NOT be required by the self-check: iotop is absent from a default RHEL
// install, and a missing tool that no collector uses must not fail the check.
func TestCheckBinaryPathsToleratesMissingOptionalTools(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	c := &cfg.Collect.Commands
	c.Sudo = touch(t, dir, "sudo")
	c.Hasys = touch(t, dir, "hasys")
	c.Hagrp = touch(t, dir, "hagrp")
	c.Hastatus = touch(t, dir, "hastatus")
	c.Vxdg = touch(t, dir, "vxdg")
	c.Vxdisk = touch(t, dir, "vxdisk")
	c.Vradmin = touch(t, dir, "vradmin")
	c.Vxprint = touch(t, dir, "vxprint")
	c.Systemctl = touch(t, dir, "systemctl")

	// Deliberately missing, and allowed to be.
	c.Vxstat = filepath.Join(dir, "absent-vxstat")
	c.Iotop = filepath.Join(dir, "absent-iotop")

	got := checkBinaryPaths(cfg)
	if !got.ok {
		t.Fatalf("missing optional tools must not fail the check: %s", got.detail)
	}
}

// A missing command that a collector actually invokes must still fail.
func TestCheckBinaryPathsCatchesMissingRequiredCommand(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	c := &cfg.Collect.Commands
	c.Sudo = touch(t, dir, "sudo")
	c.Hasys = touch(t, dir, "hasys")
	c.Hagrp = touch(t, dir, "hagrp")
	c.Hastatus = touch(t, dir, "hastatus")
	c.Vxdg = touch(t, dir, "vxdg")
	c.Vxdisk = touch(t, dir, "vxdisk")
	c.Vradmin = touch(t, dir, "vradmin")
	c.Vxprint = touch(t, dir, "vxprint")
	c.Systemctl = filepath.Join(dir, "absent-systemctl")

	got := checkBinaryPaths(cfg)
	if got.ok {
		t.Fatal("a missing command used by a collector must fail the check")
	}
}
