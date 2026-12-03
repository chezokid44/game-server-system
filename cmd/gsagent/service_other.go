//go:build !linux && !windows

package main

import "errors"

const defaultServiceUser = ""

var errNoService = errors.New("installing a service is supported on Windows and Linux only; run gsagent serve in the foreground")

func installService(serviceOptions) error     { return errNoService }
func uninstallService(role, bool) error       { return errNoService }
func controlService(role, string, bool) error { return errNoService }
func restartRunningServices()                 {}
func runAsService() bool                      { return false }
func cleanupOldExecutable()                   {}
