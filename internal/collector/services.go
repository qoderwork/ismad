package collector

import (
	"context"
	"strings"

	"go.uber.org/zap"
)

// services checks systemd units with a single `systemctl list-units` call,
// then one `is-active` per unit (systemctl has no batch is-active).
type services struct{}

func init() { MustRegister(&services{}) }

func (c *services) Name() string { return "services" }

func (c *services) Collect(ctx context.Context, env *Env) []Report {
	out := make([]Report, 0, len(env.Cfg.Collect.Services))
	if len(env.Cfg.Collect.Services) == 0 {
		return out
	}

	// One batch call to distinguish "not_found" from "inactive".
	list, err := env.Runner.Systemctl(ctx, "list-units", "--type=service", "--all", "--no-legend")
	listErr := err
	if err == nil {
		listErr = list.Err
	}
	units := map[string]bool{}
	if listErr == nil {
		for _, line := range strings.Split(list.Stdout, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 {
				units[strings.TrimSuffix(fields[0], ".service")] = true
			}
		}
	}

	for _, svc := range env.Cfg.Collect.Services {
		select {
		case <-ctx.Done():
			return out
		default:
		}
		label := svc.Label
		if label == "" {
			label = svc.Unit
		}
		status := "UNKNOWN"
		detail := ""
		switch {
		case listErr != nil:
			detail = "systemctl_list_error: " + listErr.Error()
		case !units[svc.Unit]:
			status, detail = "not_found", "service_unit_not_found"
		default:
			active, err := env.Runner.Systemctl(ctx, "is-active", svc.Unit)
			switch {
			case err != nil || active.Err != nil:
				detail = "systemctl_is_active_error"
			default:
				status = strings.TrimSpace(active.Stdout)
				if status == "" {
					status = "UNKNOWN"
				}
			}
		}
		if status != "active" {
			env.Log.Warn("service not active", zap.String("unit", svc.Unit), zap.String("status", status))
		}
		out = append(out, Report{
			Hostname:      env.Hostname,
			ComponentName: label,
			Status:        status,
			Detail:        detail,
		})
	}
	return out
}
