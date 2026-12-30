//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

type processTree struct {
	h   syscall.Handle
	pid int
}

var kernel = syscall.NewLazyDLL("kernel32.dll")
var newJob = kernel.NewProc("CreateJobObjectW")
var setJob = kernel.NewProc("SetInformationJobObject")
var assignJob = kernel.NewProc("AssignProcessToJobObject")
var endJob = kernel.NewProc("TerminateJobObject")
var queryJob = kernel.NewProc("QueryInformationJobObject")

type basicLimits struct {
	cpu, job             int64
	flags                uint32
	minWS, maxWS         uintptr
	active               uint32
	affinity             uintptr
	priority, scheduling uint32
}
type extendedLimits struct {
	basic  basicLimits
	io     [6]uint64
	memory [4]uintptr
}

func before(cmd *exec.Cmd) (processTree, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000}
	h, _, err := newJob.Call(0, 0)
	if h == 0 {
		return processTree{}, err
	}
	var info extendedLimits
	info.basic.flags = 0x2000 // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	ok, _, err := setJob.Call(h, 9, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if ok == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return processTree{}, err
	}
	return processTree{h: syscall.Handle(h)}, nil
}
func (t *processTree) attach(pid int) error {
	t.pid = pid
	child, err := syscall.OpenProcess(0x100|1, false, uint32(pid))
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(child)
	ok, _, e := assignJob.Call(uintptr(t.h), uintptr(child))
	if ok == 0 {
		return fmt.Errorf("cannot assign plugin job: %w", e)
	}
	return nil
}
func (t *processTree) kill() { endJob.Call(uintptr(t.h), 1) }
func (t *processTree) close() {
	if t.h != 0 {
		syscall.CloseHandle(t.h)
		t.h = 0
	}
}
func (t *processTree) count() int {
	var accounting struct {
		Times                         [4]int64
		Faults, Total, Active, Exited uint32
	}
	ok, _, _ := queryJob.Call(uintptr(t.h), 1, uintptr(unsafe.Pointer(&accounting)), unsafe.Sizeof(accounting), 0)
	if ok == 0 {
		return -1
	}
	return int(accounting.Active)
}

func lockIndex(root string) (*os.File, error) {
	name := filepath.Join(root, ".lock")
	path, e := syscall.UTF16PtrFromString(name)
	if e != nil {
		return nil, e
	}
	h, e := syscall.CreateFile(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if e != nil {
		return nil, e
	}
	return os.NewFile(uintptr(h), name), nil
}
