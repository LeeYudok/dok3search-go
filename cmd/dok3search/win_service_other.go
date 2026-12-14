//go:build !windows

package main

import "errors"

func runWindowsService(_ ServerConfig) error {
	return errors.New("--windows-service is only supported on Windows targets")
}
