//go:build !linux

package main

import "os/exec"

func configureTestProcess(*exec.Cmd) {}

func terminateTestProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
