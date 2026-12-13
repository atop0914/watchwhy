//go:build linux

package procscan

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

// MountsOf returns every mount point of the filesystem that owns dev.
//
// Searching "/" is not the same as searching the filesystem: other mounts hang
// under it, and a name for an inode on dev cannot exist on any of them. So the
// search is scoped by asking the mount table which paths mount that device —
// which also means the report can say exactly what it searched instead of
// claiming the whole machine.
//
// Mount points that cannot be stat()ed come back as blind spots rather than
// being dropped: a mount we could not identify is a mount we might not search,
// and quietly shortening the root list is how a search turns into a lie.
func MountsOf(dev uint64) ([]string, []BlindSpot, error) {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		// Without the mount table there is no bounded answer: walking "/" would
		// descend into every other filesystem and produce a budget, not a result.
		return nil, nil, fmt.Errorf("cannot read the mount table: %w", err)
	}
	points, err := mountPoints(string(raw))
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool, len(points))
	var out []string
	var blind []BlindSpot
	for _, p := range points {
		if seen[p] {
			continue
		}
		seen[p] = true
		info, err := os.Stat(p)
		if err != nil {
			blind = append(blind, BlindSpot{Path: p, Denied: isDenied(err), Reason: err.Error()})
			continue
		}
		if k, ok := keyOf(info); ok && k.Dev == dev {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, blind, nil
}

// Find walks roots looking for any of keys and returns what it saw.
//
// The walk never follows a symlink into a directory: filepath.WalkDir descends
// only into real directory entries, which is what keeps a tree of loops
// terminating, and is also why a path reached through a link cannot be reported
// as a direct name.
//
// Every per-entry failure is recorded by the callback, so WalkDir's own return
// value carries nothing: it can only be non-nil if the callback returns
// something other than nil or SkipAll, and it never does.
func Find(roots []string, keys []Key, opts WalkOptions) (Walk, error) {
	if opts.MaxEntries <= 0 {
		opts.MaxEntries = DefaultMaxEntries
	}
	w := Walk{Limit: opts.MaxEntries, Findings: make(map[Key][]Found, len(keys)), Roots: append([]string(nil), roots...)}
	if len(keys) == 0 || len(roots) == 0 {
		return w, nil
	}
	s := &searcher{keys: make(map[Key]bool, len(keys)), w: &w, all: opts.All}
	for _, k := range keys {
		s.keys[k] = true
	}
	for _, root := range roots {
		if s.done {
			break
		}
		_ = filepath.WalkDir(root, s.visit)
	}
	return w, nil
}

// FindEverywhere resolves keys against every mount of the filesystems they live
// on, and answers nothing when the mount table itself cannot be read.
func FindEverywhere(keys []Key, opts WalkOptions) (Walk, error) {
	devs := make(map[uint64]bool, len(keys))
	for _, k := range keys {
		devs[k.Dev] = true
	}
	ordered := make([]uint64, 0, len(devs))
	for dev := range devs {
		ordered = append(ordered, dev)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })

	var roots []string
	var blind []BlindSpot
	seen := make(map[string]bool)
	for _, dev := range ordered {
		points, b, err := MountsOf(dev)
		if err != nil {
			return Walk{}, err
		}
		blind = append(blind, b...)
		for _, p := range points {
			if seen[p] {
				continue
			}
			seen[p] = true
			roots = append(roots, p)
		}
	}
	w, err := Find(roots, keys, opts)
	if err != nil {
		return Walk{}, err
	}
	w.Blind = append(w.Blind, blind...)
	return w, nil
}

type searcher struct {
	keys map[Key]bool
	w    *Walk
	all  bool // list every name, not just the first per key
	done bool
}

func (s *searcher) visit(path string, d fs.DirEntry, err error) error {
	if err != nil {
		s.w.Blind = append(s.w.Blind, BlindSpot{Path: path, Denied: isDenied(err), Reason: err.Error()})
		return nil
	}
	// The budget is checked before the entry is counted, so that a truncated
	// walk reports exactly the number of entries it finished: a test that
	// asserts Entries == Limit is then a real assertion and not an approximation.
	if s.w.Entries >= s.w.Limit {
		s.w.Truncated = true
		return fs.SkipAll
	}
	s.w.Entries++
	info, ierr := d.Info()
	if ierr != nil {
		s.w.Blind = append(s.w.Blind, BlindSpot{Path: path, Denied: isDenied(ierr), Reason: ierr.Error()})
		return nil
	}
	if d.Type()&fs.ModeSymlink == 0 {
		if k, ok := keyOf(info); ok && s.keys[k] {
			s.add(k, Found{Path: path, Evidence: EvidenceDirect})
		}
		return s.finish()
	}
	// A symlink's own inode is the link's, never the target's, and inotify
	// follows links when the watch is added. So the question for a link is
	// "where does it point", and the answer is a name that leads to the object
	// rather than a name of the object.
	target, terr := os.Stat(path)
	if terr != nil {
		s.w.Blind = append(s.w.Blind, BlindSpot{Path: path, Denied: isDenied(terr), Reason: terr.Error()})
		return nil
	}
	if k, ok := keyOf(target); ok && s.keys[k] {
		s.add(k, Found{Path: path, Evidence: EvidenceResolved})
	}
	return s.finish()
}

// add records a name, once. The same path cannot normally be visited twice, but
// two mounts of the same filesystem can hand back the same string, and a
// duplicate line in the report reads like two names for one inode.
func (s *searcher) add(k Key, f Found) {
	for _, seen := range s.w.Findings[k] {
		if seen.Path == f.Path {
			return
		}
	}
	s.w.Findings[k] = append(s.w.Findings[k], f)
	if s.all {
		return
	}
	// Enough to answer: every key has one name. Walking the rest of the tree
	// would only find more names for inodes we have already named, and the
	// budget is shared with the inodes we have not reached yet.
	for key := range s.keys {
		if len(s.w.Findings[key]) == 0 {
			return
		}
	}
	s.done = true
}

// finish turns "we have answered" into the end of the walk.
func (s *searcher) finish() error {
	if !s.done {
		return nil
	}
	s.w.StoppedAll = true
	return fs.SkipAll
}

// keyOf reads the identity of one directory entry. The device goes through
// KernelDev for the same reason Stat does: stat and fdinfo describe one device
// in two encodings, and this key has to be comparable with a watch's sdev.
func keyOf(info fs.FileInfo) (Key, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Key{}, false
	}
	return Key{Dev: KernelDev(uint64(st.Dev)), Ino: uint64(st.Ino)}, true
}

// isDenied says whether the failure was a refusal rather than an absence.
func isDenied(err error) bool {
	return errors.Is(err, fs.ErrPermission)
}
