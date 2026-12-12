package procscan

import (
	"fmt"

	"github.com/atop0914/watchwhy/internal/fdinfo"
)

// Target is one path reduced to the only two numbers that decide whether it is
// already watched: the device its inode lives on and the inode itself. Both are
// raw values, taken from the same fields the kernel compares, because st_dev and
// fdinfo's sdev are one encoding and the major:minor pair is another.
type Target struct {
	Path string
	Dev  uint64 // raw st_dev, comparable with fdinfo's sdev
	Ino  uint64
}

// Device splits Dev for display only; matching must use Dev itself.
func (t Target) Device() (major, minor uint32) { return fdinfo.SplitDev(t.Dev) }

// PathErrorKind is the answer to "why could this path not be resolved". The
// three real reasons are kept apart because they mean different things to the
// reader: a path that is not there is a typo or a stale config, a path we may
// not look at is a permission story, and a path with a non-directory in the
// middle is a shape error that no amount of privileges will fix.
type PathErrorKind string

// The ways a path can fail to resolve.
const (
	PathMissing PathErrorKind = "missing"
	PathDenied  PathErrorKind = "denied"
	PathNotDir  PathErrorKind = "not-a-directory"
	PathOther   PathErrorKind = "other"
)

// PathError carries the path, the class, and the kernel's own words. The class
// is for choosing the sentence; the wrapped error is for the person debugging.
type PathError struct {
	Path string
	Kind PathErrorKind
	Err  error
}

func (e *PathError) Error() string {
	return fmt.Sprintf("%s: %s (%v)", e.Path, e.Kind, e.Err)
}

// Unwrap keeps errors.Is/As working through the classification.
func (e *PathError) Unwrap() error { return e.Err }
