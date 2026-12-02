package collector

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"go.uber.org/zap"
)

// vvr is the only collector that keeps local threshold judgement, matching
// the legacy script: `consistent, up-to-date` / `consistent, behind (SRL: ...)`.
type vvr struct{}

func init() { MustRegister(&vvr{}) }

func (c *vvr) Name() string { return "vvr" }

func (c *vvr) Collect(ctx context.Context, env *Env) []Report {
	// 1. disk group: `vxdg list`, second line first field
	dgRes, err := env.Runner.Veritas(ctx, "vxdg", "list")
	if err != nil || dgRes.Err != nil {
		return unknown(env, "vxdg_failed")
	}
	lines := strings.Split(dgRes.Stdout, "\n")
	dg := ""
	if len(lines) >= 2 {
		if f := strings.Fields(lines[1]); len(f) > 0 {
			dg = f[0]
		}
	}
	if dg == "" {
		return unknown(env, "vxdg_parse_failed")
	}

	// 2. RVG: `vradmin printrvg`, second RvgName line
	rvgRes, err := env.Runner.Veritas(ctx, "vradmin", "printrvg")
	if err != nil || rvgRes.Err != nil {
		return unknown(env, "printrvg_failed")
	}
	// Real `vradmin printrvg` output uses "RvgName: <name>" with a trailing
	// colon, indented under Primary/Secondary. Legacy used
	// `awk '/RvgName/{print $2}' | sed -n '2p'`, i.e. match anywhere in the
	// line and take field 2. Mirror that exactly.
	rvg := ""
	n := 0
	for _, line := range strings.Split(rvgRes.Stdout, "\n") {
		if !strings.Contains(line, "RvgName") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n++
		if n == 2 {
			rvg = f[1]
			break
		}
	}
	if rvg == "" {
		return unknown(env, "printrvg_parse_failed")
	}

	// 3. replication status
	statusRes, err := env.Runner.Veritas(ctx, "vradmin", "-g", dg, "-l", "repstatus", rvg)
	if err != nil || statusRes.Err != nil {
		return report(env, rvg, "UNKNOWN")
	}
	status := c.judge(env, statusRes.Stdout)
	return report(env, rvg, status)
}

func (c *vvr) judge(env *Env, output string) string {
	behindKB := 0
	srlPercent := 0
	srlDetails := ""
	dataStatus := ""

	for _, line := range strings.Split(output, "\n") {
		if m := reDataStatus.FindStringSubmatch(line); len(m) > 1 {
			dataStatus = strings.TrimSpace(m[1])
		}
		if !strings.Contains(strings.ToLower(line), "logging to:") {
			continue
		}
		if m := reSRL.FindStringSubmatch(line); len(m) > 1 {
			srlDetails = strings.TrimSpace(m[1])
		}
		if m := reBehind.FindStringSubmatch(line); len(m) > 1 {
			behindKB, _ = strconv.Atoi(m[1])
		}
		if m := rePercent.FindStringSubmatch(line); len(m) > 1 {
			srlPercent, _ = strconv.Atoi(m[1])
		}
	}

	thrKB := int64(env.Cfg.Collect.VVR.LogThreshold)
	thrPct := env.Cfg.Collect.VVR.SRLPercentThreshold
	behind := int64(behindKB) > thrKB
	pctHigh := srlPercent > thrPct

	var status string
	switch {
	case !behind && !pctHigh:
		status = "consistent, up-to-date"
	case srlDetails != "":
		status = fmt.Sprintf("consistent, behind (SRL: %s)", srlDetails)
	default:
		var reasons []string
		if behind {
			reasons = append(reasons, fmt.Sprintf("KB threshold exceeded (%dKB > %dKB)", behindKB, thrKB))
		}
		if pctHigh {
			reasons = append(reasons, fmt.Sprintf("Percentage threshold exceeded (%d%% > %d%%)", srlPercent, thrPct))
		}
		status = fmt.Sprintf("consistent, behind [%s]", strings.Join(reasons, "; "))
	}

	// Log the judgement basis: VVR is the only collector that makes a local
	// decision, so the raw numbers and thresholds are essential for triage.
	cmpKB, cmpPct := "≤", "≤"
	if behind {
		cmpKB = ">"
	}
	if pctHigh {
		cmpPct = ">"
	}
	env.Log.Info("VVR replication status",
		zap.String("basis", fmt.Sprintf("Logging behind %dKB (%s %dKB threshold) and SRL usage %d%% (%s %d%% threshold)",
			behindKB, cmpKB, thrKB, srlPercent, cmpPct, thrPct)),
		zap.String("data_status", dataStatus),
		zap.String("result", status),
	)
	return status
}

var (
	reSRL        = regexp.MustCompile(`(?i)SRL\s*\(([^)]*)\)`)
	reBehind     = regexp.MustCompile(`(?i)([0-9]+)\s+Kbytes\s+behind`)
	rePercent    = regexp.MustCompile(`([0-9]+)\s*%\s+full`)
	reDataStatus = regexp.MustCompile(`(?i)Data status:\s*(.+)$`)
)

func report(env *Env, component, status string) []Report {
	return []Report{{Hostname: env.Hostname, ComponentName: component, Status: status}}
}

func unknown(env *Env, why string) []Report {
	env.Log.Warn("vvr collection failed", zap.String("reason", why))
	return report(env, "vvr", "UNKNOWN")
}
