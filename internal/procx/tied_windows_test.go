package procx

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A process started tied ends with the one that started it, even when that one is killed; what it starts with Outlive goes on.
func TestATiedProcessEndsWithTheOneThatStartedIt(t *testing.T) {
	switch os.Getenv("PROCX_TIED") {
	case "parent":
		cmd := exec.Command(os.Args[0], "-test.run=^TestATiedProcessEndsWithTheOneThatStartedIt$")
		cmd.Env = append(os.Environ(), "PROCX_TIED=child")
		cmd.Stdout = os.Stdout
		if err := StartTied(cmd); err != nil {
			fmt.Println("error:", err)
		}
		time.Sleep(time.Minute)
		return
	case "child":
		out := Outlive(exec.Command("ping", "-n", "30", "127.0.0.1"))
		if err := out.Start(); err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Println("pids", os.Getpid(), out.Process.Pid)
		time.Sleep(time.Minute)
		return
	}
	parent := exec.Command(os.Args[0], "-test.run=^TestATiedProcessEndsWithTheOneThatStartedIt$")
	parent.Env = append(os.Environ(), "PROCX_TIED=parent")
	stdout, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Process.Kill(); _ = parent.Wait() }()
	line, _ := bufio.NewReader(stdout).ReadString('\n')
	fields := strings.Fields(line)
	if len(fields) != 3 || fields[0] != "pids" {
		t.Fatalf("the child said %q", line)
	}
	open := func(field string) syscall.Handle {
		pid, _ := strconv.Atoi(field)
		h, err := syscall.OpenProcess(processSynchronize|processTerminate, false, uint32(pid))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	child, outlived := open(fields[1]), open(fields[2])
	defer syscall.CloseHandle(child)
	defer func() { _ = syscall.TerminateProcess(outlived, 1); syscall.CloseHandle(outlived) }()
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if e, _ := syscall.WaitForSingleObject(child, 10000); e != syscall.WAIT_OBJECT_0 {
		t.Fatal("the child goes on without the process that started it")
	}
	if e, _ := syscall.WaitForSingleObject(outlived, 300); e != syscall.WAIT_TIMEOUT {
		t.Fatal("what was started to outlive ended too")
	}
}
