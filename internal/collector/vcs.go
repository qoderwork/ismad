package collector

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// nodeState runs `hasys -state` and extracts the column for the local host.
// Legacy awk: `$1 ~ h {print $3}`.
type nodeState struct{}

func init() { MustRegister(&nodeState{}) }

func (c *nodeState) Name() string { return "node_state" }

func (c *nodeState) Collect(ctx context.Context, env *Env) []Report {
	report := func(status string) []Report {
		return []Report{{Hostname: env.Hostname, ComponentName: "node", Status: status}}
	}
	res, err := env.Runner.Veritas(ctx, "hasys", "-state")
	if err != nil || res.Err != nil {
		return report("UNKNOWN")
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && strings.Contains(f[0], env.Hostname) {
			return report(f[2])
		}
	}
	return report("UNKNOWN")
}

// serviceGroups runs `hagrp -state` and extracts each configured SG for the
// local host. Legacy awk: `$1 == sg && $3 ~ h {gsub(/^\|/,"",$4); gsub(/\|$/,"",$4); print $4}`.
type serviceGroups struct{}

func init() { MustRegister(&serviceGroups{}) }

func (c *serviceGroups) Name() string { return "service_groups" }

func (c *serviceGroups) Collect(ctx context.Context, env *Env) []Report {
	out := make([]Report, 0, len(env.Cfg.Collect.ServiceGroups))
	if len(env.Cfg.Collect.ServiceGroups) == 0 {
		return out
	}
	res, err := env.Runner.Veritas(ctx, "hagrp", "-state")
	if err != nil || res.Err != nil {
		for _, sg := range env.Cfg.Collect.ServiceGroups {
			out = append(out, Report{Hostname: env.Hostname, ComponentName: sg, Status: "UNKNOWN"})
		}
		return out
	}
	lines := strings.Split(res.Stdout, "\n")
	for _, sg := range env.Cfg.Collect.ServiceGroups {
		status := "UNKNOWN"
		for _, line := range lines {
			f := strings.Fields(line)
			if len(f) >= 4 && f[0] == sg && strings.Contains(f[2], env.Hostname) {
				// hagrp wraps state in pipes ("|OFFLINE|"). Trimming can yield
				// an empty string for malformed input ("|"), which must not be
				// reported as a valid status — NMS would treat "" as unknown
				// anyway, so normalise to UNKNOWN here.
				if v := strings.Trim(f[3], "|"); v != "" {
					status = v
					break
				}
			}
		}
		out = append(out, Report{Hostname: env.Hostname, ComponentName: sg, Status: status})
	}
	return out
}

// haSummary runs `hastatus -sum` and parses configured sections (default "N":
// remote cluster state). Legacy code only used section N in production.
type haSummary struct{}

func init() { MustRegister(&haSummary{}) }

func (c *haSummary) Name() string { return "ha_summary" }

func (c *haSummary) Collect(ctx context.Context, env *Env) []Report {
	out := []Report{}
	res, err := env.Runner.Veritas(ctx, "hastatus", "-sum")
	if err != nil || res.Err != nil {
		return out
	}
	sections := env.Cfg.Collect.HAsections
	if len(sections) == 0 {
		sections = []string{"N"}
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		if len(line) == 0 {
			continue
		}
		section := string(line[0])
		if !contains(sections, section) {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		switch section {
		case "A": // SYSTEM STATE: A system state frozen
			frozen := ""
			if len(f) >= 4 {
				frozen = f[3]
			}
			out = append(out, Report{
				Hostname:      env.Hostname,
				ComponentName: "system_" + f[1],
				Status:        fmt.Sprintf("%s_frozen%s", f[2], frozen),
			})
		case "B": // GROUP STATE: B group system probed autodisabled |state|
			if len(f) < 6 {
				continue
			}
			out = append(out, Report{
				Hostname:      env.Hostname,
				ComponentName: fmt.Sprintf("group_%s_%s", f[1], f[2]),
				Status:        fmt.Sprintf("%s_probed%s_auto%s", strings.Trim(f[5], "|"), f[3], f[4]),
			})
		case "M": // WAN HEARTBEAT: M heartbeat to state
			// f[3] is required here; the shared len(f) >= 3 guard is not
			// enough and indexing it would panic on a truncated line.
			if len(f) < 4 {
				continue
			}
			out = append(out, Report{
				Hostname:      env.Hostname,
				ComponentName: fmt.Sprintf("heartbeat_%s_to_%s", f[1], f[2]),
				Status:        f[3],
			})
		case "N": // REMOTE CLUSTER: N cluster state
			out = append(out, Report{Hostname: env.Hostname, ComponentName: f[1], Status: f[2]})
		case "O": // REMOTE SYSTEM
			frozen := ""
			if len(f) >= 4 {
				frozen = f[3]
			}
			out = append(out, Report{
				Hostname:      env.Hostname,
				ComponentName: "remote_system_" + reColon.ReplaceAllString(f[1], "_"),
				Status:        fmt.Sprintf("%s_frozen%s", f[2], frozen),
			})
		case "P": // REMOTE GROUP
			if len(f) < 6 {
				continue
			}
			out = append(out, Report{
				Hostname:      env.Hostname,
				ComponentName: fmt.Sprintf("remote_group_%s_%s", f[1], reColon.ReplaceAllString(f[2], "_")),
				Status:        fmt.Sprintf("%s_probed%s_auto%s", strings.Trim(f[5], "|"), f[3], f[4]),
			})
		}
	}
	return out
}

var reColon = regexp.MustCompile(`[:]`)

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
