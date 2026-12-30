package main

import (
	"os/exec"
	"syscall"
)

func hideChild(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000} }
func aliveChild(pid int) bool {
	h, err := syscall.OpenProcess(0x100000, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	rc, err := syscall.WaitForSingleObject(h, 0)
	return err == nil && rc == 258
}
