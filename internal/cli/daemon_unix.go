//go:build unix

package cli

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup keeps signals sent to the daemon's process group, such as
// Ctrl-C in a terminal, from reaching cmd.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
