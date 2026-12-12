package remote

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func isLegacyJob(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "meta.json"))
	return os.IsNotExist(err)
}

func legacyJob(dir string) (Job, error) {
	j := Job{ID: filepath.Base(dir), State: "lost"}
	meta, err := legacyText(dir, "meta")
	if err != nil {
		return j, err
	}
	if fields := strings.SplitN(meta, "|", 3); len(fields) >= 2 {
		j.Started, j.Exe = fields[0], fields[1]
		if len(fields) == 3 {
			j.Cwd = fields[2]
		}
	}
	code, err := legacyText(dir, "exit")
	if err != nil && !os.IsNotExist(err) {
		return j, err
	}
	if code != "" {
		j.State, j.Exit = "exited", code
	} else if handle, _ := legacyProcess(dir); handle != 0 {
		syscall.CloseHandle(handle)
		j.State = "running"
	}
	return j, nil
}

func legacyText(dir, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(decodeLegacyRecord(b)), nil
}

var legacyCodePage = jobKernel.NewProc("MultiByteToWideChar")

func decodeLegacyRecord(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if data, ok := strings.CutPrefix(string(b), "\uFEFF"); ok {
		return data
	}
	if len(b) >= 2 && (b[0] == 0xff && b[1] == 0xfe || b[0] == 0xfe && b[1] == 0xff) {
		var order binary.ByteOrder = binary.LittleEndian
		if b[0] == 0xfe {
			order = binary.BigEndian
		}
		text := make([]uint16, (len(b)-2)/2)
		for i := range text {
			text[i] = order.Uint16(b[2+i*2:])
		}
		return syscall.UTF16ToString(text)
	}
	// Windows PowerShell Set-Content writes BOM-less records using the
	// active ANSI code page. Convert them before parsing working directories.
	size, _, _ := legacyCodePage.Call(0, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, 0)
	if size == 0 {
		return string(b)
	}
	text := make([]uint16, size)
	n, _, _ := legacyCodePage.Call(0, 0, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(unsafe.Pointer(&text[0])), size)
	if n == 0 {
		return string(b)
	}
	return syscall.UTF16ToString(text[:n])
}

func legacyProcess(dir string) (syscall.Handle, uint64) {
	pidText, _ := legacyText(dir, "pid")
	startText, _ := legacyText(dir, "pidstart")
	pid, pidErr := strconv.ParseUint(pidText, 10, 32)
	start, startErr := strconv.ParseUint(startText, 10, 64)
	if pidErr != nil || startErr != nil || pid == 0 {
		return 0, 0
	}
	const queryLimitedInformation = 0x1000
	h, err := syscall.OpenProcess(queryLimitedInformation|syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return 0, 0
	}
	var created, exited, kernel, user syscall.Filetime
	err = syscall.GetProcessTimes(h, &created, &exited, &kernel, &user)
	const dotNetEpoch = 504911232000000000
	ticks := uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)
	state, waitErr := syscall.WaitForSingleObject(h, 0)
	if err != nil || ticks+dotNetEpoch != start || waitErr != nil || state != syscall.WAIT_TIMEOUT {
		syscall.CloseHandle(h)
		return 0, 0
	}
	return h, pid
}

func stopLegacyJob(ctx context.Context, dir string) (stopResult, error) {
	h, pid := legacyProcess(dir)
	if h == 0 {
		return stopResult{"not-running"}, nil
	}
	// Retain the process object so its PID cannot be recycled while taskkill
	// walks the old runner's tree.
	defer syscall.CloseHandle(h)
	cmd := exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe"), "/PID", strconv.FormatUint(pid, 10), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if out, err := cmd.CombinedOutput(); err != nil {
		return stopResult{}, fmt.Errorf("stop legacy job: %w: %s", err, strings.TrimSpace(string(out)))
	}
	f, err := os.OpenFile(filepath.Join(dir, "exit"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return stopResult{"stopped"}, nil
	}
	if err != nil {
		return stopResult{}, err
	}
	_, writeErr := f.WriteString("137")
	closeErr := f.Close()
	if writeErr != nil {
		return stopResult{}, writeErr
	}
	return stopResult{"stopped"}, closeErr
}
