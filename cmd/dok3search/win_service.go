package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
)

const windowsServiceName = "dok3search"

// ServiceLifecycleState represents SCM lifecycle states reported to Windows.
type ServiceLifecycleState uint8

const (
	ServiceStartPending ServiceLifecycleState = iota + 1
	ServiceRunning
	ServiceStopPending
	ServiceStopped
)

// ServiceStatusReporter receives lifecycle state transitions.
type ServiceStatusReporter func(state ServiceLifecycleState, ok bool)

// RunServiceLifecycle drives StartPending -> Running -> StopPending -> Stopped deterministically.
func RunServiceLifecycle(ctx context.Context, report ServiceStatusReporter, run func(ctx context.Context, onReady func()) error) error {
	report(ServiceStartPending, true)
	var readyOnce sync.Once
	onReady := func() {
		readyOnce.Do(func() {
			report(ServiceRunning, true)
		})
	}
	err := run(ctx, onReady)
	report(ServiceStopPending, true)
	report(ServiceStopped, err == nil)
	return err
}

func openServiceLogFile(dataDir string) *os.File {
	if dataDir == "" {
		return nil
	}
	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(logDir, "dok3search-service.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil
	}
	return f
}
