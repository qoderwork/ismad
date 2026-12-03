package config

import (
	"path/filepath"
	"testing"
)

// The shipped sample config must stay loadable and strictly valid. If a field
// is renamed in code but configs/ismad.yaml is forgotten, KnownFields(true)
// makes this test fail instead of letting operators discover it at deploy time.
func TestShippedSampleConfigIsValid(t *testing.T) {
	path := filepath.Join("..", "..", "configs", "ismad.yaml")
	c, err := LoadFile(path)
	if err != nil {
		t.Fatalf("configs/ismad.yaml does not match the schema: %v", err)
	}
	if err := Validate(c); err != nil {
		t.Fatalf("configs/ismad.yaml fails validation: %v", err)
	}

	// Spot-check that documented defaults survive the round trip.
	if c.General.Interval <= 0 {
		t.Fatalf("sample interval must be positive, got %v", c.General.Interval)
	}
	if c.NMS.URL == "" {
		t.Fatal("sample nms.url must not be empty")
	}
	if len(c.Collect.Commands.Hasys) == 0 {
		t.Fatal("sample must define collect.commands.hasys")
	}
	if c.Service.User == "" {
		t.Fatal("sample must define service.user")
	}
	if len(c.Collect.Services) == 0 || len(c.Collect.ServiceGroups) == 0 || len(c.Collect.Volumes) == 0 {
		t.Fatal("sample must define services, service_groups and volumes")
	}
}

// Default() and the sample must agree on the fields operators rely on; a
// divergence here means the docs and the binary disagree out of the box.
func TestSampleMatchesDefaults(t *testing.T) {
	path := filepath.Join("..", "..", "configs", "ismad.yaml")
	sample, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	def := Default()

	if sample.Push.LogPayload != def.Push.LogPayload {
		t.Errorf("push.log_payload: sample=%v default=%v", sample.Push.LogPayload, def.Push.LogPayload)
	}
	if sample.Collect.VVR.LogThreshold != def.Collect.VVR.LogThreshold {
		t.Errorf("vvr.log_threshold: sample=%v default=%v", sample.Collect.VVR.LogThreshold, def.Collect.VVR.LogThreshold)
	}
	if len(sample.Collect.HAsections) != len(def.Collect.HAsections) {
		t.Errorf("ha_sections: sample=%v default=%v", sample.Collect.HAsections, def.Collect.HAsections)
	}
	if sample.Collect.Disk.DiskGroup != def.Collect.Disk.DiskGroup {
		t.Errorf("disk.disk_group: sample=%q default=%q", sample.Collect.Disk.DiskGroup, def.Collect.Disk.DiskGroup)
	}
}
