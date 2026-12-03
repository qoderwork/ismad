package svc

import (
	"strings"
	"testing"

	"ismad/internal/config"
)

func TestRenderUnitHasCriticalFields(t *testing.T) {
	cfg := config.Default()
	cfg.Service.User = "nms"
	cfg.Service.BinaryPath = "/usr/local/bin/ismad"
	cfg.Service.ConfigPath = "/etc/ismad/ismad.yaml"

	data, err := RenderUnit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(data)

	must := []string{
		"User=nms",
		"ExecStart=/usr/local/bin/ismad run --config /etc/ismad/ismad.yaml",
		"Restart=always",
		"WantedBy=multi-user.target",
	}
	for _, m := range must {
		if !strings.Contains(unit, m) {
			t.Errorf("unit missing %q", m)
		}
	}
}

// NoNewPrivileges breaks sudo: it disables the setuid transition sudo relies
// on, which would kill every collector. This must never be emitted.
func TestRenderUnitNeverSetsNoNewPrivileges(t *testing.T) {
	cfg := config.Default()
	data, err := RenderUnit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "NoNewPrivileges=yes") {
		t.Fatal("NoNewPrivileges=yes would break sudo -n; must not be set")
	}
}

func TestRenderUnitWatchdog(t *testing.T) {
	cfg := config.Default()
	cfg.Watchdog.Enabled = true
	cfg.General.Interval = config.DurationOf(20 * 1e9) // 20s
	data, err := RenderUnit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(data)
	// The daemon pings once per cycle, so WatchdogSec must be derived from
	// general.interval (20s x 3 = 60), not from any separate watchdog setting.
	if !strings.Contains(unit, "WatchdogSec=60") {
		t.Fatalf("WatchdogSec should be 3x the cycle interval (60), got:\n%s", unit)
	}
	if !strings.Contains(unit, "NotifyAccess=main") {
		t.Fatal("watchdog requires NotifyAccess=main")
	}
}

func TestRenderUnitWatchdogScalesWithInterval(t *testing.T) {
	cfg := config.Default()
	cfg.Watchdog.Enabled = true
	cfg.General.Interval = config.DurationOf(120 * 1e9) // 120s
	data, err := RenderUnit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "WatchdogSec=360") {
		t.Fatalf("WatchdogSec should track the interval (120x3=360):\n%s", data)
	}
}

func TestRenderUnitWatchdogDisabledOmitsSec(t *testing.T) {
	cfg := config.Default()
	cfg.Watchdog.Enabled = false
	data, err := RenderUnit(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "WatchdogSec") {
		t.Fatal("disabled watchdog must not emit WatchdogSec")
	}
}

func TestRenderUnitWithoutGroupOmitsGroupLine(t *testing.T) {
	cfg := config.Default()
	cfg.Service.Group = ""
	data, _ := RenderUnit(cfg)
	if strings.Contains(string(data), "Group=") {
		t.Fatal("empty group must not emit a Group= line (systemd uses primary group)")
	}
}

func TestRenderSudoersOnlyVeritasCommands(t *testing.T) {
	cfg := config.Default()
	var b strings.Builder
	if err := RenderSudoers(cfg, "nms", &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	if !strings.Contains(out, "nms ALL=(root) NOPASSWD:") {
		t.Fatalf("missing sudoers header:\n%s", out)
	}
	for _, cmd := range []string{
		"/opt/VRTS/bin/hasys",
		"/opt/VRTS/bin/hagrp",
		"/opt/VRTS/bin/hastatus",
		"/usr/sbin/vxdg",
		"/usr/sbin/vradmin",
		"/usr/sbin/vxprint",
		"/usr/sbin/vxdisk",
	} {
		if !strings.Contains(out, cmd) {
			t.Errorf("sudoers missing %s", cmd)
		}
	}
}

func TestRenderSudoersEmptyUserFails(t *testing.T) {
	cfg := config.Default()
	cfg.Service.User = ""
	var b strings.Builder
	if err := RenderSudoers(cfg, "", &b); err == nil {
		t.Fatal("expected error when no user can be resolved")
	}
}

func TestRenderSudoersDeduplicatesPaths(t *testing.T) {
	cfg := config.Default()
	cfg.Collect.Commands.Hasys = "/opt/VRTS/bin/hasys"
	cfg.Collect.Commands.Hagrp = "/opt/VRTS/bin/hasys" // duplicate
	var b strings.Builder
	if err := RenderSudoers(cfg, "nms", &b); err != nil {
		t.Fatal(err)
	}
	if strings.Count(b.String(), "/opt/VRTS/bin/hasys") != 1 {
		t.Fatalf("duplicate command path not deduplicated:\n%s", b.String())
	}
}

// Regression: sudoers requires comma-separated commands. Generating
// "cmd1 \<newline> cmd2" makes sudo read it as a single command whose argument
// is cmd2, so no NOPASSWD grant matches and every sudo-backed collector returns
// UNKNOWN. This shipped once and broke a production host.
func TestRenderSudoersCommaSeparatesCommands(t *testing.T) {
	var buf strings.Builder
	cfg := config.Default()
	if err := RenderSudoers(cfg, "nms", &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	var cmdLines []string
	for _, l := range lines {
		if strings.HasPrefix(l, "    /") {
			cmdLines = append(cmdLines, l)
		}
	}
	if len(cmdLines) < 2 {
		t.Fatalf("expected several command lines, got %d:/n%s", len(cmdLines), out)
	}
	// Every command except the last must end with a comma (before the
	// continuation backslash).
	for i, l := range cmdLines {
		l = strings.TrimSpace(l)
		if i == len(cmdLines)-1 {
			if strings.HasSuffix(l, ",") || strings.HasSuffix(l, "\\") {
				t.Errorf("last command must have no continuation: %q", l)
			}
			continue
		}
		// The continuation means the raw line ends with a backslash; the comma
		// must come immediately before it.
		if !strings.HasSuffix(l, `, \`) {
			t.Errorf("command %d must end with comma+continuation, got %q", i, l)
		}
	}
}

// vxstat and iotop are granted for operator troubleshooting even though no
// collector calls them; existing InfoScale hosts already allow both, and a
// freshly generated snippet must not silently drop them.
func TestRenderSudoersIncludesTroubleshootingTools(t *testing.T) {
	var buf strings.Builder
	cfg := config.Default()
	if err := RenderSudoers(cfg, "nms", &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"/usr/sbin/vxstat", "/usr/bin/iotop"} {
		if !strings.Contains(out, want) {
			t.Errorf("sudoers snippet missing %s:/n%s", want, out)
		}
	}
}
