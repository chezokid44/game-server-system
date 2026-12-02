package main

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

var (
	stopOnce sync.Once
	stopCh   = make(chan struct{})
)

// requestStop asks the running command to shut down cleanly, as Ctrl+C
// does. The Windows service handler uses it.
func requestStop() { stopOnce.Do(func() { close(stopCh) }) }

// stopContext is cancelled on Ctrl+C, SIGTERM or requestStop.
func stopContext() (context.Context, context.CancelFunc) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}
