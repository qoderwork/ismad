package collector

import (
	"testing"

	"go.uber.org/zap"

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
