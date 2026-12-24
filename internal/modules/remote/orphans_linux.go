package remote

import "syscall"

// adoptOrphans makes this process the parent of the descendants whose own parent ends, so it can tell when they end also where no init
// buries them (a container).
func adoptOrphans() {
	const setChildSubreaper = 36
	_, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, setChildSubreaper, 1, 0)
}
