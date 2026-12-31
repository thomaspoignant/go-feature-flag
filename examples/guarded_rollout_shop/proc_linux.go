package main

import (
	"os/exec"
	"syscall"
)

// tie kills the process when the runner dies, even with kill -9.
func tie(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
}
