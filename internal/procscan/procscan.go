// Package procscan walks a /proc tree and reports the inotify instances and
// watches held by one UID.
//
// Two decisions in here are not stylistic:
//
//  1. The subject is a UID and it is the *real* UID, because that is what the
//     kernel charges. A sudo'd process holds its watches against the account
//     that started it, so it belongs in that account's budget, not in root's.
//
//  2. A process we cannot read is recorded as a gap, never skipped silently.
//     Skipping would lower the total, and a lowered total reads as headroom.
package procscan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/atop0914/watchwhy/internal/fdinfo"
)

// DefaultRoot is where the process table lives.
const DefaultRoot = "/proc"

// ErrUnsupported is returned on platforms that have no inotify and therefore no
// answer. Returning an empty result there would be worse than an error: callers
// would print "0 watches, 0 instances" for a question that was never asked.
var ErrUnsupported = errors.New("inotify is a Linux interface; this platform has none")

// inotifyAnonInode is what readlink(2) returns for an inotify descriptor.
const inotifyAnonInode = "anon_inode:inotify"

// Defaults for Options. They are exported because the command line shows them:
// a budget the user cannot name is a budget they cannot raise.
const (
	DefaultMaxProcesses  = 4096
	DefaultMaxFDsPerProc = 8192
)

// Options bounds the walk. A /proc that grows while we read it can make an
// unbounded scan hang, and a hang on the machine you are debugging is a
// spectacularly unhelpful failure mode.
type Options struct {
	MaxProcesses  int // default DefaultMaxProcesses
	MaxFDsPerProc int // default DefaultMaxFDsPerProc
}

// The two budgets that can end a walk early.
const (
	KindProcesses   = "processes"
	KindDescriptors = "descriptors"
)

// Truncation records a budget that ended a walk early. It is deliberately not a
// Gap, because the two say different things: a gap means something refused us
// and part of the answer is missing, while a truncation means we chose to stop
// and the answer is a lower bound. Both make the report incomplete; only one of
// them is about permission, and merging them would let the report blame the
// kernel for a limit we set ourselves.
//
// PID is 0 for KindProcesses: that budget is not about any one process.
type Truncation struct {
	PID   int
	Kind  string
	Limit int
}

// Instance is one inotify descriptor of one process.
type Instance struct {
	FD      int
	Watches []fdinfo.Watch
}

// Process is one process of the subject UID.
type Process struct {
	PID       int
	RealUID   int
	EffUID    int // differs from RealUID when the program is setuid
	Comm      string
	Instances []Instance
}

// WatchCount sums the watches of all instances of this process.
func (p Process) WatchCount() int {
	n := 0
	for _, inst := range p.Instances {
		n += len(inst.Watches)
	}
	return n
}

// Gap is something we could not read, kept by name so the report can say which
// part of the total is missing.
type Gap struct {
	PID    int
	Reason string
}

// Result is the answer. Totals are only meaningful together with Gaps and
// Truncations: a total with either is a lower bound, and the caller must say so.
type Result struct {
	Root        string
	UID         int
	Processes   []Process
	Gaps        []Gap
	Truncations []Truncation
	ProcSeen    int
}

// WatchCount is the number of watches held by the subject UID, as observed.
func (r Result) WatchCount() int {
	n := 0
	for _, p := range r.Processes {
		n += p.WatchCount()
	}
	return n
}

// InstanceCount is the number of inotify descriptors held by the subject UID.
func (r Result) InstanceCount() int {
	n := 0
	for _, p := range r.Processes {
		n += len(p.Instances)
	}
	return n
}

// Complete reports whether every process of the UID was read, in full. Totals
// are exact only when this is true.
func (r Result) Complete() bool { return len(r.Gaps) == 0 && len(r.Truncations) == 0 }

// Holders returns the processes that actually hold an inotify descriptor, in
// PID order. A process with no descriptor is not a row: it spent nothing, and
// listing it makes the one line that matters harder to find. Descriptors with
// no watches stay in, because an empty instance still consumes the instance
// limit.
func (r Result) Holders() []Process {
	out := make([]Process, 0, len(r.Processes))
	for _, p := range r.Processes {
		if len(p.Instances) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// Scan walks root. It returns an error only when the root itself cannot be
// listed; individual unreadable processes become gaps.
func Scan(root string, uid int, opts Options) (Result, error) {
	if opts.MaxProcesses <= 0 {
		opts.MaxProcesses = DefaultMaxProcesses
	}
	if opts.MaxFDsPerProc <= 0 {
		opts.MaxFDsPerProc = DefaultMaxFDsPerProc
	}
	if root == "" {
		root = DefaultRoot
	}
	if !inotifyPlatform {
		// No inotify, no answer. An empty Result here would be read as "nothing
		// is watching anything", which is a different and false statement.
		return Result{}, ErrUnsupported
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return Result{}, fmt.Errorf("cannot list %s: %w", root, err)
	}
	res := Result{Root: root, UID: uid}
	for _, e := range entries {
		pid, ok := parsePID(e.Name())
		if !ok {
			continue
		}
		if res.ProcSeen >= opts.MaxProcesses {
			res.Truncations = append(res.Truncations, Truncation{Kind: KindProcesses, Limit: opts.MaxProcesses})
			break
		}
		res.ProcSeen++
		p, gaps, cuts := scanProcess(root, pid, uid, opts)
		res.Gaps = append(res.Gaps, gaps...)
		res.Truncations = append(res.Truncations, cuts...)
		if p != nil {
			res.Processes = append(res.Processes, *p)
		}
	}
	sort.Slice(res.Processes, func(i, j int) bool { return res.Processes[i].PID < res.Processes[j].PID })
	sort.Slice(res.Gaps, func(i, j int) bool {
		if res.Gaps[i].PID != res.Gaps[j].PID {
			return res.Gaps[i].PID < res.Gaps[j].PID
		}
		return res.Gaps[i].Reason < res.Gaps[j].Reason
	})
	// Read order is readdir order, which is not stable; a report whose caveat
	// lines move between runs is hard to diff.
	sort.Slice(res.Truncations, func(i, j int) bool {
		if res.Truncations[i].PID != res.Truncations[j].PID {
			return res.Truncations[i].PID < res.Truncations[j].PID
		}
		return res.Truncations[i].Kind < res.Truncations[j].Kind
	})
	return res, nil
}

// parsePID accepts only the numeric directory names: the table also holds
// "self", "net", "sys" and friends, which are not processes.
func parsePID(name string) (int, bool) {
	if name == "" || name[0] < '0' || name[0] > '9' {
		return 0, false
	}
	pid, err := strconv.Atoi(name)
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func scanProcess(root string, pid, uid int, opts Options) (*Process, []Gap, []Truncation) {
	base := filepath.Join(root, strconv.Itoa(pid))
	real, eff, err := readUIDs(filepath.Join(base, "status"))
	if err != nil {
		// A process that exited between readdir and now is not a gap: the table
		// changes under any reader, and counting that as "unreadable" would make
		// every scan on a busy machine incomplete.
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, []Gap{{PID: pid, Reason: err.Error()}}, nil
	}
	if real != uid {
		return nil, nil, nil
	}
	p := &Process{PID: pid, RealUID: real, EffUID: eff, Comm: readComm(base)}
	res, err := scanFDs(base, pid, opts)
	if err != nil {
		return p, []Gap{{PID: pid, Reason: err.Error()}}, nil
	}
	p.Instances = res.instances
	return p, res.gaps, res.truncations
}

type fdResult struct {
	instances   []Instance
	gaps        []Gap
	truncations []Truncation
}

func scanFDs(base string, pid int, opts Options) (fdResult, error) {
	dir := filepath.Join(base, "fdinfo")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fdResult{}, nil // exited mid-scan
		}
		return fdResult{}, fmt.Errorf("cannot read %s: %w", dir, err)
	}
	var out fdResult
	seen := 0
	for _, e := range entries {
		fd, ok := parsePID(e.Name())
		if !ok {
			continue
		}
		if seen >= opts.MaxFDsPerProc {
			// Our own budget, not the kernel's refusal: the descriptors after
			// this point are not "unreadable", they are unread. Saying it as a
			// gap would blame the process for a limit we set.
			out.truncations = append(out.truncations, Truncation{PID: pid, Kind: KindDescriptors, Limit: opts.MaxFDsPerProc})
			break
		}
		seen++
		// Whether this descriptor is an inotify one is a readlink question, not
		// an fdinfo one: an instance with no watches yet has an fdinfo file with
		// no inotify line in it, indistinguishable from a plain file's. readlink
		// says "anon_inode:inotify" in that case, and that is the only signal.
		target, err := os.Readlink(filepath.Join(base, "fd", e.Name()))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // descriptor closed between readdir and readlink
			}
			out.gaps = append(out.gaps, Gap{PID: pid, Reason: fmt.Sprintf("cannot read fd/%s: %v", e.Name(), err)})
			continue
		}
		if target != inotifyAnonInode {
			continue
		}
		text, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // descriptor closed between readlink and read
			}
			out.gaps = append(out.gaps, Gap{PID: pid, Reason: fmt.Sprintf("cannot read fdinfo/%s: %v", e.Name(), err)})
			continue
		}
		inst, err := fdinfo.Parse(fd, string(text))
		if err != nil {
			out.gaps = append(out.gaps, Gap{PID: pid, Reason: err.Error()})
			continue
		}
		out.instances = append(out.instances, Instance{FD: inst.FD, Watches: inst.Watches})
	}
	return out, nil
}

// readUIDs returns the real and effective UID from /proc/<pid>/status.
func readUIDs(path string) (real, eff int, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "Uid:") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "Uid:"))
		if len(fields) < 2 {
			return 0, 0, fmt.Errorf("%s: Uid line has %d fields", path, len(fields))
		}
		if real, err = strconv.Atoi(fields[0]); err != nil {
			return 0, 0, fmt.Errorf("%s: real uid %q is not a number", path, fields[0])
		}
		if eff, err = strconv.Atoi(fields[1]); err != nil {
			return 0, 0, fmt.Errorf("%s: effective uid %q is not a number", path, fields[1])
		}
		return real, eff, nil
	}
	return 0, 0, fmt.Errorf("%s: no Uid line", path)
}

// readComm is a display name only. /proc/<pid>/comm is the thread group leader's
// name, which is the right thing to print for "which program is this".
func readComm(base string) string {
	raw, err := os.ReadFile(filepath.Join(base, "comm"))
	if err != nil {
		return "?"
	}
	return strings.TrimSpace(string(raw))
}
