package collector

import (
	"context"
	"testing"

	"go.uber.org/zap"

	"ismad/internal/config"
	"ismad/internal/xcmd"
)

// fuzzRunner feeds arbitrary bytes as command output so parsers see malformed
// input: binary junk, truncated lines, huge numbers, fake section headers.
type fuzzRunner struct{ out string }

func (f *fuzzRunner) Veritas(_ context.Context, _ string, _ ...string) (xcmd.Result, error) {
	return xcmd.Result{Stdout: f.out}, nil
}

func (f *fuzzRunner) Systemctl(_ context.Context, _ ...string) (xcmd.Result, error) {
	return xcmd.Result{Stdout: f.out}, nil
}

func fuzzEnv(out string) *Env {
	c := config.Default()
	c.Collect.VVR.LogThreshold = config.ByteSize(1 << 30)
	c.Collect.VVR.SRLPercentThreshold = 1
	return &Env{Cfg: c, Hostname: "nms1", Runner: &fuzzRunner{out: out}, Log: zap.NewNop()}
}

// FuzzVVRJudge targets the only collector that parses numbers out of prose.
// Guarantees: no panic, and the result is always one of the documented strings.
func FuzzVVRJudge(f *testing.F) {
	seeds := []string{
		"",
		"Logging to: SRL ( 24 Kbytes behind, 0 % full )\nData status: consistent\n",
		"Logging to: SRL ( 999999999999999999999 Kbytes behind, 100 % full )\n",
		"Logging to:\n",
		"Logging to: SRL (",
		"Data status:",
		"RvgName: nmsdg_rvg\n",
		"\x00\x01\x02\xff\xfe",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, out string) {
		env := fuzzEnv(out)
		status := (&vvr{}).judge(env, out)
		if status == "" {
			t.Fatalf("empty status for input %q", out)
		}
		switch {
		case status == "consistent, up-to-date":
		case len(status) > 18 && status[:18] == "consistent, behind":
		default:
			t.Fatalf("unexpected status %q for input %q", status, out)
		}
	})
}

// FuzzCollectorsPipe feeds arbitrary output through every collector to prove
// none of them panics or returns a report with an empty component name.
func FuzzCollectorsPipe(f *testing.F) {
	for _, s := range []string{
		"",
		"#System Attribute Value\nlocalclus:nms1 SysState RUNNING\n",
		"#Group Attribute System Value\nnms-sg State localclus:nms1 |OFFLINE|\n",
		"A nms1 RUNNING\nN NMS-REMOTE RUNNING\n",
		"V NAME RVG KSTATE STATE LENGTH\nv logvol nmsdg_rvg ENABLED ACTIVE 2.92t\n",
		"dg list\nnmsdg\n",
		"Replicated Data Set: nmsdg_rvg\n\tRvgName: nmsdg_rvg\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, out string) {
		env := fuzzEnv(out)
		for _, c := range []Collector{
			&nodeState{}, &serviceGroups{}, &haSummary{}, &volumes{}, &disks{}, &vvr{},
		} {
			reports := SafeCollect(context.Background(), c, env)
			for _, r := range reports {
				if r.ComponentName == "" {
					t.Fatalf("%s produced empty componentName for input %q", c.Name(), out)
				}
				if r.Status == "" {
					t.Fatalf("%s produced empty status for input %q", c.Name(), out)
				}
			}
		}
	})
}
