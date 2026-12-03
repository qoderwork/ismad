package collector

import (
	"context"
	"errors"
	"testing"

	"go.uber.org/zap"

	"ismad/internal/config"
	"ismad/internal/xcmd"
)

// fakeRunner returns canned stdout per command key / systemctl subcommand.
type fakeRunner struct {
	veritas map[string]string // key -> stdout
	sysctl  map[string]string // first arg -> stdout
	fail    map[string]bool
}

func (f *fakeRunner) Veritas(_ context.Context, key string, _ ...string) (xcmd.Result, error) {
	if f.fail[key] {
		return xcmd.Result{Err: errors.New("sudo failed")}, nil
	}
	out, ok := f.veritas[key]
	if !ok {
		return xcmd.Result{Err: errors.New("no fixture")}, nil
	}
	return xcmd.Result{Stdout: out}, nil
}

func (f *fakeRunner) Systemctl(_ context.Context, args ...string) (xcmd.Result, error) {
	if len(args) == 0 {
		return xcmd.Result{}, nil
	}
	if out, ok := f.sysctl[args[0]]; ok {
		return xcmd.Result{Stdout: out}, nil
	}
	for k, v := range f.sysctl {
		if k == args[0] || (len(args) > 1 && k == args[len(args)-1]) {
			return xcmd.Result{Stdout: v}, nil
		}
	}
	return xcmd.Result{Stdout: ""}, nil
}

func envWith(r Runner) *Env {
	return &Env{Cfg: config.Default(), Hostname: "nms1", Runner: r, Log: zap.NewNop()}
}

// Real `hasys -state` layout (captured on nms1):
//
//	#System              Attribute               Value
//	localclus:nms1       SysState                RUNNING
func TestNodeStateParsing(t *testing.T) {
	r := &fakeRunner{veritas: map[string]string{
		"hasys": "#System Attribute Value\n" +
			"localclus:nms1 SysState RUNNING\n" +
			"localclus:nms2 SysState FAULTED\n",
	}}
	reports := (&nodeState{}).Collect(context.Background(), envWith(r))
	if len(reports) != 1 || reports[0].Status != "RUNNING" || reports[0].ComponentName != "node" {
		t.Fatalf("unexpected: %+v", reports)
	}
}

func TestNodeStateMissingHost(t *testing.T) {
	r := &fakeRunner{veritas: map[string]string{
		"hasys": "localclus:nms2 SysState RUNNING\n",
	}}
	reports := (&nodeState{}).Collect(context.Background(), envWith(r))
	if reports[0].Status != "UNKNOWN" {
		t.Fatalf("expected UNKNOWN when host absent, got %q", reports[0].Status)
	}
}

// Real `hagrp -state` layout (captured on nms1):
//
//	#Group    Attribute  System            Value
//	nms-sg    State      localclus:nms1    |OFFLINE|
func TestServiceGroupsParsing(t *testing.T) {
	r := &fakeRunner{veritas: map[string]string{
		"hagrp": "#Group Attribute System Value\n" +
			"nms-sg State localclus:nms1 |OFFLINE|\n" +
			"rvg-sg State localclus:nms1 |ONLINE|\n" +
			"vvrnetwork-sg State localclus:nms1 |OFFLINE|\n",
	}}
	reports := (&serviceGroups{}).Collect(context.Background(), envWith(r))
	got := map[string]string{}
	for _, rp := range reports {
		got[rp.ComponentName] = rp.Status
	}
	if got["nms-sg"] != "OFFLINE" || got["rvg-sg"] != "ONLINE" || got["vvrnetwork-sg"] != "OFFLINE" {
		t.Fatalf("unexpected SG statuses: %v", got)
	}
}

func TestHASummarySectionN(t *testing.T) {
	r := &fakeRunner{veritas: map[string]string{
		"hastatus": "A nms1 RUNNING\nN NMS-REMOTE RUNNING\n",
	}}
	reports := (&haSummary{}).Collect(context.Background(), envWith(r))
	if len(reports) != 1 {
		t.Fatalf("expected only section N, got %+v", reports)
	}
	if reports[0].ComponentName != "NMS-REMOTE" || reports[0].Status != "RUNNING" {
		t.Fatalf("unexpected: %+v", reports[0])
	}
}

func TestVolumesParsing(t *testing.T) {
	r := &fakeRunner{veritas: map[string]string{
		"vxprint": "V  NAME RVG KSTATE STATE LENGTH\n" +
			"v  logvol nmsdg_rvg ENABLED ACTIVE 2.92t\n" +
			"v  srl nmsdg_rvg ENABLED ACTIVE 50.00g\n",
	}}
	reports := (&volumes{}).Collect(context.Background(), envWith(r))
	got := map[string]string{}
	for _, rp := range reports {
		got[rp.ComponentName] = rp.Status
	}
	if got["logvol"] != "ENABLED_ACTIVE" || got["srl"] != "ENABLED_ACTIVE" {
		t.Fatalf("unexpected volumes: %v", got)
	}
	// Configured volumes with no data must be reported as UNKNOWN, not omitted.
	if got["mrvol"] != "UNKNOWN" {
		t.Fatalf("missing volume should be UNKNOWN, got %q", got["mrvol"])
	}
}

func TestVVRFullChain(t *testing.T) {
	r := &fakeRunner{veritas: map[string]string{
		"vxdg":      "dg list\nnmsdg\n",
		"vradmin":   "", // handled per-call below
		"repstatus": "",
	}}
	// vradmin is called twice with different args; use a closure runner.
	cr := &callRunner{outputs: map[string]string{
		"printrvg":  "Replicated Data Set: nmsdg_rvg\nPrimary:\n\tRvgName: nmsdg_rvg\nSecondary:\n\tRvgName: nmsdg_rvg\n",
		"repstatus": "Logging to: SRL ( 24 Kbytes behind, 0 % full )\nData status: consistent\n",
	}}
	env := envWith(cr)
	env.Cfg.Collect.VVR.LogThreshold = config.ByteSize(1 << 30)
	env.Cfg.Collect.VVR.SRLPercentThreshold = 1

	reports := (&vvr{}).Collect(context.Background(), env)
	if len(reports) != 1 {
		t.Fatalf("expected 1 report, got %+v", reports)
	}
	if reports[0].ComponentName != "nmsdg_rvg" {
		t.Fatalf("RVG name not parsed (colon format): %q", reports[0].ComponentName)
	}
	if reports[0].Status != "consistent, up-to-date" {
		t.Fatalf("unexpected status: %q", reports[0].Status)
	}
	_ = r
}

// callRunner dispatches on the last non-flag argument (printrvg / repstatus).
type callRunner struct {
	outputs map[string]string
}

func (c *callRunner) Veritas(_ context.Context, _ string, args ...string) (xcmd.Result, error) {
	key := "vxdg"
	for _, a := range args {
		if _, ok := c.outputs[a]; ok {
			key = a
		}
	}
	if key == "vxdg" {
		return xcmd.Result{Stdout: "dg list\nnmsdg\n"}, nil
	}
	return xcmd.Result{Stdout: c.outputs[key]}, nil
}

func (c *callRunner) Systemctl(context.Context, ...string) (xcmd.Result, error) {
	return xcmd.Result{}, nil
}

func TestCollectorPanicIsContained(t *testing.T) {
	env := envWith(&fakeRunner{})
	env.Log = zap.NewNop()
	reports := SafeCollect(context.Background(), &panicky{}, env)
	if len(reports) != 1 || reports[0].Status != "PANIC" {
		t.Fatalf("panic not converted to PANIC report: %+v", reports)
	}
}

type panicky struct{}

func (panicky) Name() string { return "panicky" }
func (panicky) Collect(context.Context, *Env) []Report {
	panic("boom")
}

func TestCollectorsRegistered(t *testing.T) {
	names := map[string]bool{}
	for _, c := range All() {
		if c.Name() == "" {
			t.Fatal("collector with empty name")
		}
		if names[c.Name()] {
			t.Fatalf("duplicate collector %q", c.Name())
		}
		names[c.Name()] = true
	}
	for _, w := range []string{"disks", "ha_summary", "node_state", "service_groups", "services", "volumes", "vvr"} {
		if !names[w] {
			t.Fatalf("collector %q not registered", w)
		}
	}
}

// Regression: a truncated M line used to index f[3] with only 3 fields and
// panic the whole collector. Fuzzing (FuzzCollectorsPipe) found this.
func TestHASummaryTruncatedLineDoesNotPanic(t *testing.T) {
	cfg := config.Default()
	cfg.Collect.HAsections = []string{"M"}
	r := &fakeRunner{veritas: map[string]string{
		"hastatus": "M hb1 hb2\n", // missing the state column
	}}
	env := &Env{Cfg: cfg, Hostname: "nms1", Runner: r, Log: zap.NewNop()}
	if got := (&haSummary{}).Collect(context.Background(), env); len(got) != 0 {
		t.Fatalf("expected no report for truncated line, got %+v", got)
	}
}

// Regression: "|" trims to an empty status; it must normalise to UNKNOWN.
func TestServiceGroupEmptyPipeBecomesUnknown(t *testing.T) {
	r := &fakeRunner{veritas: map[string]string{
		"hagrp": "nms-sg State localclus:nms1 |\n",
	}}
	reports := (&serviceGroups{}).Collect(context.Background(), envWith(r))
	for _, rp := range reports {
		if rp.ComponentName == "nms-sg" && rp.Status != "UNKNOWN" {
			t.Fatalf("empty pipe should yield UNKNOWN, got %q", rp.Status)
		}
	}
}
