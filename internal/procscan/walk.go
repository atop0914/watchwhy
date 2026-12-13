package procscan

import (
	"fmt"
	"sort"
	"strings"
)

// Key is one inode, named the way the kernel names it: the device it lives on
// and the inode number within that device.
//
// The pair is not a refinement, it is the identity. An inode number is unique
// only inside one filesystem, so a bare number identifies nothing: /dev (dev
// 146) and /dev/shm (dev 149) on this machine are two tmpfs with the same magic,
// each numbering from its own counter, and both hand out low inode numbers.
// Matching on the inode alone reports a name on another mount as a name for this
// object, and the direction of that error is "here is a path that is not yours".
type Key struct {
	Dev uint64
	Ino uint64
}

// Evidence is how a name for a Key was established. The difference is the
// difference between "this name is the object" and "this name leads to the
// object"; somebody about to edit a watch list needs the two apart, because
// removing the alias does not remove the watch.
type Evidence string

// The two ways a name can be a name for an inode.
const (
	// EvidenceDirect: a directory entry whose own inode is the key. This is a
	// real name of the object. Several of them can exist, and that is what a
	// hard link is.
	EvidenceDirect Evidence = "direct"
	// EvidenceResolved: a symbolic link whose target resolves to the key.
	// inotify_add_watch follows symlinks, so adding a watch at the link path
	// watches the object at the end of it. The link is not the watched thing,
	// which means the link's own path never shows up as a direct entry for a
	// watched inode.
	EvidenceResolved Evidence = "resolved"
)

// Found is one name the search produced.
type Found struct {
	Path     string
	Evidence Evidence
}

// BlindSpot is somewhere the walk could not look.
//
// Denied separates "I was not allowed" from "it was gone when I got there". The
// first means part of the answer is missing because of permissions and has to be
// reported as such; the second is ordinary churn on a live machine, and counting
// it the same way would make every scan on a busy box look incomplete — which is
// the same mistake as counting a vanished process as a gap.
type BlindSpot struct {
	Path   string
	Denied bool
	Reason string
}

// WalkOptions bounds a search.
type WalkOptions struct {
	MaxEntries int  // 0 means DefaultMaxEntries
	All        bool // list every name instead of stopping at the first per key
}

// DefaultMaxEntries bounds a search. Directory entries are the unit, not
// seconds: a wall-clock budget makes a report that cannot be reproduced, and a
// test that cannot be written.
const DefaultMaxEntries = 200000

// Walk is the result of one search for a set of keys.
//
// Entries is what the budget counted. Truncated means we reached that budget;
// StoppedAll means we stopped earlier because every key already had at least one
// name. Both leave names uncollected, so both have to be disclosed — but they
// are different events (a limit we hit, versus collecting enough to answer), and
// merging them would turn "I stopped on purpose" into "the machine is too big".
type Walk struct {
	Roots      []string
	Findings   map[Key][]Found
	Entries    int
	Limit      int
	Truncated  bool
	StoppedAll bool
	Blind      []BlindSpot
}

// Names returns the names found for key in a stable order: real entries before
// links, then alphabetically. The kernel hands out directory entries in no
// particular order, and a report that reshuffles between runs cannot be diffed
// against yesterday's.
func (w Walk) Names(k Key) []Found {
	out := append([]Found(nil), w.Findings[k]...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Evidence != out[j].Evidence {
			return out[i].Evidence == EvidenceDirect
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// Denied counts the places the walk was refused.
func (w Walk) Denied() int {
	n := 0
	for _, b := range w.Blind {
		if b.Denied {
			n++
		}
	}
	return n
}

// Vanished counts the places that were gone when the walk arrived. It is
// reported, but it is not a denial: a file can be deleted while a walk is
// running, and no permission was involved.
func (w Walk) Vanished() int {
	n := 0
	for _, b := range w.Blind {
		if !b.Denied {
			n++
		}
	}
	return n
}

// KeysOf returns the distinct inodes this scan's watches point at, in a stable
// order. One inode can be watched by many processes and many instances; it is
// still one question, and asking it once per watch would walk the filesystem
// once per watch.
func KeysOf(r Result) []Key {
	seen := make(map[Key]bool)
	var out []Key
	for _, p := range r.Processes {
		for _, inst := range p.Instances {
			for _, w := range inst.Watches {
				k := Key{Dev: w.SDev, Ino: w.Ino}
				if seen[k] {
					continue
				}
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	sortKeys(out)
	return out
}

// sortKeys orders keys by device then inode: the order two runs agree on.
func sortKeys(keys []Key) {
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Dev != keys[j].Dev {
			return keys[i].Dev < keys[j].Dev
		}
		return keys[i].Ino < keys[j].Ino
	})
}

// mountPoints returns the mount point of every line of a mountinfo table.
//
// The format is fixed by the kernel: after the mount ID, the parent ID, the
// major:minor pair and the root within the filesystem comes the mount point,
// which is field five. Later fields are optional tags and then a "-" separator,
// so the mount point is read by position, not by scanning for a marker.
//
// A line that does not have five fields makes this fail instead of shortening
// the list: a short root list is a search that silently did not happen, and the
// answer it produces is "this inode has no name" for every inode on the mount we
// dropped.
//
// The kernel escapes space, tab, newline and backslash in that field as octal,
// so a mount point at "/media/My\040Disk" is one directory whose name contains a
// space. Reading it raw would stat a path that does not exist and drop the mount
// for the same reason.
func mountPoints(text string) ([]string, error) {
	var out []string
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return nil, fmt.Errorf("mountinfo line %d: %d fields, need at least 5", n+1, len(fields))
		}
		out = append(out, unescapeOctal(fields[4]))
	}
	return out, nil
}

// unescapeOctal decodes the \ooo escapes the kernel writes into mountinfo.
func unescapeOctal(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		// A backslash followed by exactly three octal digits. Anything else is
		// a literal character: the kernel only escapes what would break the
		// line format, and a lone backslash in a name stays a backslash.
		if s[i] == '\\' && i+3 < len(s) {
			if v, ok := octalTriple(s[i+1 : i+4]); ok {
				b.WriteByte(v)
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// octalTriple decodes exactly three octal digits.
func octalTriple(s string) (byte, bool) {
	if len(s) != 3 {
		return 0, false
	}
	var v int
	for i := 0; i < 3; i++ {
		c := s[i]
		if c < '0' || c > '7' {
			return 0, false
		}
		v = v*8 + int(c-'0')
	}
	if v > 255 {
		return 0, false
	}
	return byte(v), true
}
