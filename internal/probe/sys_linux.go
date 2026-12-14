//go:build linux

package probe

import "syscall"

// watchMask is what a real watcher asks for. It changes neither the cost nor
// the permission of the call — the mask is not an access check — so the probe
// asks for everything, which is what the code the reader is debugging will ask
// for. Asking for less would make "granted" a claim about a weaker call.
const watchMask = syscall.IN_ALL_EVENTS

// real is the kernel. Every method here is one system call and nothing else:
// no goroutine, no buffering, no reading.
type real struct{}

func (real) init1() (int, error) {
	return syscall.InotifyInit1(syscall.IN_CLOEXEC)
}

func (real) addWatch(fd int, path string) (int, error) {
	return syscall.InotifyAddWatch(fd, path, watchMask)
}

func (real) rmWatch(fd int, wd uint32) error {
	_, err := syscall.InotifyRmWatch(fd, wd)
	return err
}

func (real) closeFD(fd int) error { return syscall.Close(fd) }
