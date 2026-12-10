//go:build !windows

package devstackcmd

import (
	"os"
	"os/exec"
)

// noEcho turns the terminal's echo off with stty and reports false when f is not a terminal.
func noEcho(f *os.File) (restore func(), ok bool) {
	stty := func(arg string) error {
		cmd := exec.Command("stty", arg)
		cmd.Stdin = f
		return cmd.Run()
	}
	if stty("-echo") != nil {
		return nil, false
	}
	return func() { _ = stty("echo") }, true
}
