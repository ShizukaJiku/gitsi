package remote

import (
	"context"
	"encoding/base64"
	"fmt"
	"os/exec"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/ShizukaJiku/gitsi/internal/winps"
)

var (
	jobKernel    = syscall.NewLazyDLL("kernel32.dll")
	createJob    = jobKernel.NewProc("CreateJobObjectW")
	setJobInfo   = jobKernel.NewProc("SetInformationJobObject")
	assignJob    = jobKernel.NewProc("AssignProcessToJobObject")
	queryJobInfo = jobKernel.NewProc("QueryInformationJobObject")
)

func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}

const (
	breakAwayFromJob         = 0x01000000
	createNoWindow           = 0x08000000
	extendedLimitInformation = 9
	killOnJobClose           = 0x2000
)

type basicJobLimits struct {
	processTime, jobTime         int64
	flags                        uint32
	minWorkingSet, maxWorkingSet uintptr
	activeProcesses              uint32
	affinity                     uintptr
	priority, scheduling         uint32
}

type jobLimits struct {
	basic                                                      basicJobLimits
	io                                                         [6]uint64
	processMemory, jobMemory, peakProcessMemory, peakJobMemory uintptr
}

var detachWorker = func(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: breakAwayFromJob | createNoWindow}
}

func jobCommand(a startArgs) *exec.Cmd {
	script := "$ProgressPreference = 'SilentlyContinue'; [Console]::OutputEncoding = [Text.Encoding]::UTF8; " + wrap("", a.Command)
	c := winps.Command(context.Background(), "-NoProfile", "-NonInteractive", "-OutputFormat", "Text", "-EncodedCommand", encodePS(script))
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	return c
}

func startGroup(c *exec.Cmd) (func() error, error) {
	h, _, err := createJob.Call(0, 0)
	if h == 0 {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	limits := jobLimits{basic: basicJobLimits{flags: killOnJobClose}}
	if ok, _, err := setJobInfo.Call(h, extendedLimitInformation, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits)); ok == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return nil, fmt.Errorf("set job limits: %w", err)
	}
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		syscall.CloseHandle(syscall.Handle(h))
		return nil, err
	}
	if ok, _, err := assignJob.Call(h, uintptr(self)); ok == 0 {
		syscall.CloseHandle(syscall.Handle(h))
		return nil, fmt.Errorf("assign supervisor to job object: %w", err)
	}
	// The worker owns the only handle. Its exit closes the handle and terminates
	// all remaining descendants. Children inherit membership before they run.
	if err := c.Start(); err != nil {
		return nil, err
	}
	return func() error {
		exit := c.Wait()
		// Preserve Windows PowerShell Start-Process -Wait semantics: even if
		// the shell exits first, keep supervising the processes it spawned.
		const basicAccountingInformation = 1
		var stats struct {
			times                                                            [4]int64
			pageFaults, totalProcesses, activeProcesses, terminatedProcesses uint32
		}
		for {
			ok, _, _ := queryJobInfo.Call(h, basicAccountingInformation, uintptr(unsafe.Pointer(&stats)), unsafe.Sizeof(stats), 0)
			if ok == 0 || stats.activeProcesses <= 1 {
				return exit
			}
			time.Sleep(100 * time.Millisecond)
		}
	}, nil
}

func stopGroup(*exec.Cmd) bool { return true }
