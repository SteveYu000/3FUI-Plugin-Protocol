package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func hideChild(c *exec.Cmd) {}
func aliveChild(pid int) bool {
	b, e := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if e != nil {
		return false
	}
	s := string(b)
	part := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return len(part) > 0 && part[0] != "Z"
}
