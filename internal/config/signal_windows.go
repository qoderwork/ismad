//go:build windows

package config

import "context"

// Windows has no SIGHUP; file watching still provides hot reload.
func startHUP(_ context.Context, _ chan<- struct{}) {}
