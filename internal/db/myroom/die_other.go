//go:build !linux

package myroom

import "os/exec"

func die(*exec.Cmd) {}
