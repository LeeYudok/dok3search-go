package main

import (
	"context"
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

// serviceLogConfig gives a service, which has no console, a log file in the
// data folder unless another one is configured.
func serviceLogConfig(cfg ServerConfig) LogConfig {
	if cfg.Log.File == "" && cfg.DataDir != "" {
		cfg.Log.File = filepath.Join(cfg.DataDir, "logs", "dok3search-service.log")
	}
	return cfg.Log
}
