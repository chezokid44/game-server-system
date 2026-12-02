//go:build !windows

package privnet

import "os/exec"

func hideWindow(*exec.Cmd) {}
