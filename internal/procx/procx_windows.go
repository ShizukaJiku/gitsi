package procx

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32                      = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW          = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject   = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject  = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject        = kernel32.NewProc("TerminateJobObject")
	procQueryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
	procNtResumeProcess           = syscall.NewLazyDLL("ntdll.dll").NewProc("NtResumeProcess")
)

const (
	jobObjectBasicAccountingInformation = 1
	jobObjectBasicProcessIDList         = 3
	jobObjectExtendedLimitInformation   = 9
	jobObjectLimitBreakawayOK           = 0x0800
	jobObjectLimitKillOnJobClose        = 0x2000
	processSetQuota                     = 0x0100
	processTerminate                    = 0x0001
	processSuspendResume                = 0x0800
	processSynchronize                  = 0x00100000
	createSuspended                     = 0x00000004
)

// jobLimits is JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
type jobLimits struct {
	perProcessUserTimeLimit int64
	perJobUserTimeLimit     int64
	limitFlags              uint32
	minimumWorkingSetSize   uintptr
	maximumWorkingSetSize   uintptr
	activeProcessLimit      uint32
	affinity                uintptr
	priorityClass           uint32
	schedulingClass         uint32
	io                      [6]uint64
	processMemoryLimit      uintptr
	jobMemoryLimit          uintptr
	peakProcessMemoryUsed   uintptr
	peakJobMemoryUsed       uintptr
}

// jobAccounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type jobAccounting struct {
	totalUserTime             int64
	totalKernelTime           int64
	thisPeriodTotalUserTime   int64
	thisPeriodTotalKernelTime int64
	totalPageFaultCount       uint32
	totalProcesses            uint32
	activeProcesses           uint32
	totalTerminatedProcesses  uint32
}

// jobProcesses is JOBOBJECT_BASIC_PROCESS_ID_LIST with room for what a command may hold.
type jobProcesses struct {
	assigned uint32
	listed   uint32
	ids      [1024]uintptr
}

// tree is a started process and the job object that holds it and its descendants.
type tree struct {
	job  uintptr
	once sync.Once
}

// stopWait is how long stop waits for the processes to be gone: Windows ends them after TerminateJobObject returns.
const stopWait = 2 * time.Second

func (t *tree) stop() {
	t.once.Do(func() {
		deadline := time.Now().Add(stopWait)
		// the job stops counting a process when it is told to end, not when it has: wait for the processes themselves
		processes := t.processes()
		procTerminateJobObject.Call(t.job, 1)
		for _, h := range processes {
			_, _ = syscall.WaitForSingleObject(h, uint32(max(time.Until(deadline), 0).Milliseconds()))
			syscall.CloseHandle(h)
		}
		syscall.CloseHandle(syscall.Handle(t.job))
	})
}

// processes opens what the job holds now, to wait for it; the caller closes the handles.
func (t *tree) processes() []syscall.Handle {
	var list jobProcesses // when there are more, Windows fails but still fills it
	procQueryInformationJobObject.Call(t.job, jobObjectBasicProcessIDList, uintptr(unsafe.Pointer(&list)), unsafe.Sizeof(list), 0)
	var handles []syscall.Handle
	for _, id := range list.ids[:min(int(list.listed), len(list.ids))] {
		if h, err := syscall.OpenProcess(processSynchronize, false, uint32(id)); err == nil {
			handles = append(handles, h)
		}
	}
	return handles
}

// active is how many processes the job holds now.
func (t *tree) active() int {
	var a jobAccounting
	if r, _, _ := procQueryInformationJobObject.Call(t.job, jobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&a)),
		unsafe.Sizeof(a), 0); r == 0 {
		return -1
	}
	return int(a.activeProcesses)
}

func startTree(cmd *exec.Cmd) (func(), error) {
	t, err := newTree(cmd, jobObjectLimitKillOnJobClose) // if this process dies, Windows closes the handle and ends the tree
	if err != nil {
		return nil, err
	}
	return t.stop, nil
}

func startTied(cmd *exec.Cmd) error {
	_, err := newTree(cmd, jobObjectLimitKillOnJobClose|jobObjectLimitBreakawayOK) // the handle stays open until this process ends
	return err
}

func startGroup(cmd *exec.Cmd) (func(), func(), error) {
	t, err := newTree(cmd, 0) // closing the job ends nothing: only stop does
	if err != nil {
		return nil, nil, err
	}
	return t.stop, t.release, nil
}

func (t *tree) release() {
	t.once.Do(func() { syscall.CloseHandle(syscall.Handle(t.job)) })
}

// beforeJob runs between the start of the child and its entry in the job; a variable so tests can widen that gap.
var beforeJob = func() {}

// newTree starts cmd suspended and lets it run once it is in the job: a running child could start processes, or end, before that.
func newTree(cmd *exec.Cmd, limits uint32) (*tree, error) {
	job, _, err := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return nil, err
	}
	lim := jobLimits{limitFlags: limits}
	if r, _, err := procSetInformationJobObject.Call(job, jobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&lim)),
		unsafe.Sizeof(lim)); r == 0 {
		syscall.CloseHandle(syscall.Handle(job))
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createSuspended
	if err := cmd.Start(); err != nil {
		syscall.CloseHandle(syscall.Handle(job))
		return nil, err
	}
	beforeJob()
	h, err := syscall.OpenProcess(processSetQuota|processTerminate|processSuspendResume, false, uint32(cmd.Process.Pid))
	if err == nil {
		r, _, aerr := procAssignProcessToJobObject.Call(job, uintptr(h))
		if r == 0 {
			err = aerr
		} else if status, _, _ := procNtResumeProcess.Call(uintptr(h)); status != 0 {
			err = fmt.Errorf("the process could not be resumed (NTSTATUS %#x)", status)
		}
		syscall.CloseHandle(h)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		syscall.CloseHandle(syscall.Handle(job))
		return nil, err
	}
	return &tree{job: job}, nil
}

// createNoWindow is CREATE_NO_WINDOW: the child is a console program that runs without a console window.
const createNoWindow = 0x08000000

// Flags are the creation flags Background adds (exported for tests).
const Flags = createNoWindow

// detachedProcess and createNewProcessGroup are DETACHED_PROCESS and CREATE_NEW_PROCESS_GROUP.
const (
	detachedProcess       = 0x00000008
	createNewProcessGroup = 0x00000200
)

func detach(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= detachedProcess | createNewProcessGroup
}

// breakAwayFromJob is CREATE_BREAKAWAY_FROM_JOB.
const breakAwayFromJob = 0x01000000

func outlive(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= breakAwayFromJob | createNoWindow
}

func hide(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}
