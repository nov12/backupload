//go:build !unix

package cli

import "os/exec"

func ownProcessGroup(*exec.Cmd) {}
