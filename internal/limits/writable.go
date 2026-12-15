package limits

import "path/filepath"

// WriteState is what an attempt to open a limit file for writing showed. It is
// three-valued for the same reason the limit values are: a file that could not
// be opened at all says nothing about whether a write would be accepted, and
// rendering that as "read-only" would turn a missing file into a mount fact.
type WriteState string

// The three answers. They are not merged: read-only is a measurement about a
// file that exists and refuses writes, unknown is the absence of one.
const (
	Writable     WriteState = "writable"
	ReadOnly     WriteState = "read-only"
	WriteUnknown WriteState = "unknown"
)

// WriteAccess is the answer about one limit file. Problem is set only for
// WriteUnknown and carries the path and the kernel's reason.
type WriteAccess struct {
	State   WriteState
	Problem string
}

// ProbeWrite opens path for writing once and closes it immediately. It never
// writes a byte: the question is whether the file would accept one, and asking
// must not change the machine being explained.
func ProbeWrite(path string) WriteAccess {
	if path == "" {
		path = filepath.Join(DefaultDir, string(MaxUserWatches))
	}
	return probeWrite(path)
}
