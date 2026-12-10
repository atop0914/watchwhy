// Package limits reads the three kernel inotify limits.
//
// The three limits are not interchangeable and they do not fail the same call:
//
//	max_user_watches    inotify_add_watch fails with ENOSPC
//	max_user_instances  inotify_init/inotify_init1 fails with EMFILE
//	max_queued_events   nothing fails; events are silently dropped and the
//	                    reader sees a single IN_Q_OVERFLOW event instead
//
// Accounting is per UID, not per process and not per container: the kernel
// charges the user_struct of the real UID that opened the instance, so every
// process of that UID on the machine, in any container or namespace, draws
// from one budget.
package limits

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultDir is where the kernel exposes the inotify limits.
const DefaultDir = "/proc/sys/fs/inotify"

// Name identifies one of the three limits.
type Name string

// The three limits, spelled exactly as the kernel spells them.
const (
	MaxUserWatches   Name = "max_user_watches"
	MaxUserInstances Name = "max_user_instances"
	MaxQueuedEvents  Name = "max_queued_events"
)

// Value is a limit that may be unreadable. A zero Number with Known == false is
// not "no limit" and not "zero": it is "we could not ask", and callers must not
// render it as a number.
type Value struct {
	Name    Name
	Number  int
	Known   bool
	Problem string
}

// String renders the value, or the reason it has none.
func (v Value) String() string {
	if v.Known {
		return strconv.Itoa(v.Number)
	}
	return "unknown (" + v.Problem + ")"
}

// Limits is the whole readable set.
type Limits struct {
	Dir   string
	Watch Value
	Inst  Value
	Queue Value
}

// Read asks the kernel for all three limits. It never returns an error: a limit
// that cannot be read is reported as unknown, because a caller that gets an
// error would be free to skip the check and print a reassuring zero instead.
func Read(dir string) Limits {
	if dir == "" {
		dir = DefaultDir
	}
	return Limits{
		Dir:   dir,
		Watch: readValue(dir, MaxUserWatches),
		Inst:  readValue(dir, MaxUserInstances),
		Queue: readValue(dir, MaxQueuedEvents),
	}
}

// AllKnown reports whether every limit was read.
func (l Limits) AllKnown() bool {
	return l.Watch.Known && l.Inst.Known && l.Queue.Known
}

// Problems lists the limits that could not be read, in a stable order.
func (l Limits) Problems() []string {
	var out []string
	for _, v := range []Value{l.Watch, l.Inst, l.Queue} {
		if !v.Known {
			out = append(out, fmt.Sprintf("%s: %s", v.Name, v.Problem))
		}
	}
	return out
}

func readValue(dir string, name Name) Value {
	path := filepath.Join(dir, string(name))
	raw, err := os.ReadFile(path)
	if err != nil {
		return Value{Name: name, Problem: describe(err)}
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return Value{Name: name, Problem: path + ": empty"}
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		return Value{Name: name, Problem: path + ": not a number: " + text}
	}
	if n < 0 {
		return Value{Name: name, Problem: path + ": negative: " + text}
	}
	return Value{Name: name, Number: n, Known: true}
}

func describe(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Path + ": " + pe.Err.Error()
	}
	return err.Error()
}
