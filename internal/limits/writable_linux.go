//go:build linux

package limits

import (
	"errors"
	"os"
	"syscall"
)

func probeWrite(path string) WriteAccess {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err == nil {
		_ = f.Close()
		return WriteAccess{State: Writable}
	}
	return classifyWrite(path, err)
}

// classifyWrite maps one open failure onto the sentence it deserves.
//
// EROFS is the mount being read-only; EACCES and EPERM are this process not
// being allowed to write a limit another account owns. Both leave reading as
// the only thing available here, which is why they share the read-only answer.
// A missing file or an I/O error is not a statement about writability at all —
// it becomes unknown rather than a confident "read-only".
func classifyWrite(path string, err error) WriteAccess {
	if err == nil {
		return WriteAccess{State: Writable}
	}
	switch {
	case errors.Is(err, syscall.EROFS), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return WriteAccess{State: ReadOnly}
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		return WriteAccess{State: WriteUnknown, Problem: pe.Path + ": " + pe.Err.Error()}
	}
	return WriteAccess{State: WriteUnknown, Problem: path + ": " + err.Error()}
}
