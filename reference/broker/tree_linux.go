//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type processTree struct{ pid int }

func before(cmd *exec.Cmd) (processTree, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return processTree{}, nil
}
func (t *processTree) attach(pid int) error { t.pid = pid; return nil }
func (t *processTree) kill() {
	if t.pid > 0 {
		_ = syscall.Kill(-t.pid, syscall.SIGKILL)
	}
}
func (t *processTree) count() int {
	if t.pid <= 0 {
		return 0
	}
	dirs, e := os.ReadDir("/proc")
	if e != nil {
		return -1
	}
	n := 0
	for _, d := range dirs {
		if _, e := strconv.Atoi(d.Name()); e != nil {
			continue
		}
		data, e := os.ReadFile("/proc/" + d.Name() + "/stat")
		if e != nil {
			continue
		}
		s := string(data)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(f) > 2 && f[0] != "Z" && f[2] == strconv.Itoa(t.pid) {
			n++
		}
	}
	return n
}
func (t *processTree) close() {
	if t.count() != 0 {
		t.kill()
	}
}

func lockIndex(root string) (*os.File, error) {
	f, e := os.OpenFile(filepath.Join(root, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, e
	}
	return f, nil
}
