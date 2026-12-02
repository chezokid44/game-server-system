//go:build windows

package privnet

import (
	"os/exec"
	"syscall"
)

// hideWindow stops a console window flashing up when the agent runs the
// client's command-line tool.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
