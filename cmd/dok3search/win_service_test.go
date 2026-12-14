package main

import (
	"context"
	"runtime"
	"slices"
	"testing"
)

func TestServiceLifecycleTransitions(t *testing.T) {
	var states []ServiceLifecycleState
	err := RunServiceLifecycle(context.Background(), func(s ServiceLifecycleState, _ bool) {
		states = append(states, s)
	}, func(_ context.Context, onReady func()) error {
		onReady()
		return nil
	})
	if err != nil {
		t.Fatalf("RunServiceLifecycle: %v", err)
	}
	want := []ServiceLifecycleState{ServiceStartPending, ServiceRunning, ServiceStopPending, ServiceStopped}
	if !slices.Equal(states, want) {
		t.Fatalf("states = %v, want %v", states, want)
	}
	if runtime.GOOS != "windows" {
		if err := runWindowsService(ServerConfig{}); err == nil {
			t.Fatal("expected error calling --windows-service on non-Windows OS")
		}
	}
}
