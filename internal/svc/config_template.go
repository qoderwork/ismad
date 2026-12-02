package svc

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"ismad/internal/config"
)

// renderConfigTemplate produces an annotated config file for first install.
// It uses yaml.Marshal so the generated file always matches the loader schema.
func renderConfigTemplate(cfg *config.Config) ([]byte, error) {
	c := *cfg // shallow copy is enough: we only override scalar fields
	c.Service.User = cfg.Service.User
	data, err := yaml.Marshal(&c)
	if err != nil {
		return nil, fmt.Errorf("marshal config template: %w", err)
	}
	header := []byte(fmt.Sprintf(`# ismad configuration
# Installed for user: %s
# Hot reload: edit this file or send SIGHUP to the daemon.
# Invalid configs are rejected and the previous snapshot stays active.

`, cfg.Service.User))
	return append(header, data...), nil
}
