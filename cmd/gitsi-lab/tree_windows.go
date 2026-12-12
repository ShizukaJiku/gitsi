package main

import (
	"os/exec"
	"strconv"
)

func startTree(c *exec.Cmd) error { return c.Start() }
func stopTree(c *exec.Cmd) {
	_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid)).Run()
}
