package collector

import (
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"ismad/internal/config"
)

func TestVVRJudgement(t *testing.T) {
	cfg := config.Default()
	cfg.Collect.VVR.LogThreshold = config.ByteSize(1 << 30) // 1GB
	cfg.Collect.VVR.SRLPercentThreshold = 1
	env := &Env{Cfg: cfg, Hostname: "nms1", Log: zap.NewNop()}
	c := &vvr{}

	sample := `VVR Summary ...
  Logging to: SRL ( 24 Kbytes behind, 0 % full )
  Data status: consistent
`
	if got := c.judge(env, sample); got != "consistent, up-to-date" {
		t.Fatalf("up-to-date case: got %q", got)
	}

	behind := `  Logging to: SRL ( 2048 Kbytes behind, 5 % full )
`
	got := c.judge(env, behind)
	want := "consistent, behind (SRL: 2048 Kbytes behind, 5 % full)"
	if got != want {
		t.Fatalf("behind case: got %q, want %q", got, want)
	}
}

func TestVVRJudgementLogsBasis(t *testing.T) {
	cfg := config.Default()
	cfg.Collect.VVR.LogThreshold = config.ByteSize(1 << 30)
	cfg.Collect.VVR.SRLPercentThreshold = 1
	core, logs := observer.New(zapcore.InfoLevel)
	env := &Env{Cfg: cfg, Hostname: "nms1", Log: zap.New(core)}

	sample := `  Logging to: SRL ( 24 Kbytes behind, 0 % full )
  Data status: consistent, behind
`
	(&vvr{}).judge(env, sample)

	entries := logs.FilterMessage("VVR replication status").All()
	if len(entries) != 1 {
		t.Fatalf("expected 1 basis log, got %d", len(entries))
	}
	ctx := entries[0].ContextMap()
	basis, ok := ctx["basis"].(string)
	if !ok || !strings.Contains(basis, "24KB") || !strings.Contains(basis, "1073741824KB threshold") {
		t.Fatalf("basis missing numbers/thresholds: %v", ctx)
	}
	if ds, _ := ctx["data_status"].(string); ds != "consistent, behind" {
		t.Fatalf("data_status not captured: %q", ds)
	}
	if ctx["result"] != "consistent, up-to-date" {
		t.Fatalf("result mismatch: %v", ctx["result"])
	}
}
