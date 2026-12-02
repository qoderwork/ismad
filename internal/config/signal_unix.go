//go:build !windows

package config

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func startHUP(ctx context.Context, ch chan<- struct{}) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGHUP)
	go func() {
		defer signal.Stop(c)
		for {
			select {
			case <-ctx.Done():
				return
			case <-c:
				select {
				case ch <- struct{}{}:
				default: // coalesce bursts
				}
			}
		}
	}()
}
