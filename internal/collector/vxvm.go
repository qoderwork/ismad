package collector

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"go.uber.org/zap"
)

// disks parses `vxdisk -o alldgs list`, keeping only local disks whose device
// name matches the configured pattern, then only those belonging to this host.
type disks struct{}

func init() { MustRegister(&disks{}) }

func (c *disks) Name() string { return "disks" }

func (c *disks) Collect(ctx context.Context, env *Env) []Report {
	out := []Report{}
	res, err := env.Runner.Veritas(ctx, "vxdisk", "-o", "alldgs", "list")
	if err != nil || res.Err != nil {
		return out
	}
	pattern, err := regexp.Compile(env.Cfg.Collect.Disk.Pattern)
	if err != nil {
		env.Log.Error("invalid disk pattern", zap.Error(err))
		return out
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "DEVICE") {
			continue
		}
		if strings.Contains(line, "remote") || strings.Contains(line, "LVM") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		// Prefer DISK column (field 3) when present, else DEVICE.
		device := f[0]
		if len(f) >= 3 && f[2] != "-" {
			device = f[2]
		}
		if device == "-" || !pattern.MatchString(device) {
			continue
		}
		owner := strings.SplitN(device, "_", 2)[0]
		if env.Cfg.Collect.Disk.SkipLocalMismatch && owner != env.Hostname {
			continue
		}
		// Full status = everything after the 4th whitespace-separated field.
		parts := strings.Fields(line)
		status := ""
		if len(parts) > 4 {
			status = strings.Join(parts[4:], " ")
		}
		out = append(out, Report{
			Hostname:      owner,
			ComponentName: device,
			Status:        status,
		})
	}
	return out
}

// volumes parses `vxprint -g <dg> -vtf -u h`, reporting KSTATE_STATE for the
// configured volume names.
type volumes struct{}

func init() { MustRegister(&volumes{}) }

func (c *volumes) Name() string { return "volumes" }

func (c *volumes) Collect(ctx context.Context, env *Env) []Report {
	out := []Report{}
	dg := env.Cfg.Collect.Disk.DiskGroup
	if dg == "" {
		return out
	}
	res, err := env.Runner.Veritas(ctx, "vxprint", "-g", dg, "-vtf", "-u", "h")
	if err != nil || res.Err != nil {
		return out
	}
	byName := map[string]string{}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "V") || strings.Contains(line, "dcl") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		byName[f[1]] = fmt.Sprintf("%s_%s", f[3], f[4])
	}
	for _, vol := range env.Cfg.Collect.Volumes {
		status, ok := byName[vol]
		if !ok {
			status = "UNKNOWN"
		}
		out = append(out, Report{Hostname: env.Hostname, ComponentName: vol, Status: status})
	}
	return out
}
