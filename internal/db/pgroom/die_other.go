//go:build !linux

package pgroom

import "os/exec"

func die(*exec.Cmd) {}
