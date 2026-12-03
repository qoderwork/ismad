package svc

import (
	"bytes"
	"fmt"
	"text/template"
	"time"

	"ismad/internal/config"
)

const unitTemplate = `[Unit]
Description=InfoScale Monitor And Alarm Daemon (ismad)
Documentation=man:ismad(8)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User={{.User}}
{{- if .Group}}
Group={{.Group}}
{{- end}}
ExecStart={{.BinaryPath}} run --config {{.ConfigPath}}
Restart=always
RestartSec=5s
TimeoutStopSec=15s
{{- if .Watchdog}}
WatchdogSec={{.WatchdogSec}}
NotifyAccess=main
{{- end}}
LimitCORE=infinity
MemoryMax=256M
TasksMax=128
StandardOutput=journal
StandardError=journal
SyslogIdentifier=ismad
# NOTE: NoNewPrivileges= is deliberately NOT set: ismad relies on sudo -n for
# the read-only VERITAS commands. Enabling it would break every collector.
# ProtectSystem=strict is also avoided for the same reason (/opt/VRTS access).

[Install]
WantedBy=multi-user.target
`

// RenderUnit produces the systemd unit file content.
func RenderUnit(cfg *config.Config) ([]byte, error) {
	t, err := template.New("unit").Parse(unitTemplate)
	if err != nil {
		return nil, err
	}
	data := struct {
		User        string
		Group       string
		BinaryPath  string
		ConfigPath  string
		Watchdog    bool
		WatchdogSec int
	}{
		User:       cfg.Service.User,
		Group:      cfg.Service.Group,
		BinaryPath: cfg.Service.BinaryPath,
		ConfigPath: cfg.Service.ConfigPath,
		Watchdog:   cfg.Watchdog.Enabled,
		// The daemon pings once per completed cycle, so the heartbeat period
		// equals general.interval. WatchdogSec must exceed that with margin:
		// 3x tolerates two consecutive slow/failed cycles before a restart.
		WatchdogSec: int(time.Duration(cfg.General.Interval).Seconds() * 3),
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return nil, fmt.Errorf("render unit: %w", err)
	}
	return buf.Bytes(), nil
}
