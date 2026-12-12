// Package fdinfo parses the inotify lines of /proc/<pid>/fdinfo/<fd>.
//
// Those lines are the only place the kernel will tell you which paths a process
// watches: one line per watch, carrying wd, the watched inode, the device the
// inode lives on, and the event mask. Everything else about inotify is
// write-only (you can add a watch, you cannot ask for the list).
//
// The numbers are hexadecimal without a 0x prefix, and they are printed by the
// kernel's seq_file, so they never change width.
package fdinfo

import (
	"fmt"
	"strconv"
	"strings"
)

// Watch is one inotify watch as reported by the kernel.
type Watch struct {
	WD          int
	Ino         uint64
	SDev        uint64 // raw dev_t, comparable with Stat_t.Dev
	Mask        uint32
	IgnoredMask uint32
}

// SplitDev decodes a raw dev_t for display only. The kernel's two encodings of
// the same value (the 32-bit one in fdinfo and st_dev, and the wide one in
// modern stat) do not line up bit for bit, which is exactly why nothing in this
// project ever compares decoded pairs: it compares the raw number. One decoder,
// used by every printer, so two reports cannot disagree about a device.
func SplitDev(dev uint64) (major, minor uint32) {
	return uint32((dev >> 20) & 0xfff), uint32(dev & 0xfffff)
}

// Device splits SDev into major and minor for display only. Matching must use
// SDev itself: it is the same 32-bit value stat(2) returns in st_dev.
func (w Watch) Device() (major, minor uint32) {
	return SplitDev(w.SDev)
}

// Instance is one inotify file descriptor and the watches it holds.
//
// A descriptor with no watches produces no inotify line at all, which is why
// this file cannot be the thing that decides whether an fd is an inotify one:
// that question is answered by readlink(2) returning "anon_inode:inotify".
// fdinfo only answers "which paths does this instance watch".
type Instance struct {
	FD      int
	Watches []Watch
}

// Parse reads the text of one fdinfo file. It returns no watches for a
// descriptor that has none, which is normal: an instance that has not been asked
// to watch anything yet prints nothing.
//
// It reports an error when an inotify line is present but a required field is
// missing or not hexadecimal, because a half-read watch count would understate
// what a process holds, and understating usage is exactly the direction that
// makes a tool lie about headroom.
func Parse(fd int, text string) (Instance, error) {
	inst := Instance{FD: fd}
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "inotify ") {
			continue
		}
		w, err := parseWatch(line)
		if err != nil {
			return Instance{}, fmt.Errorf("fdinfo line %d: %w", n+1, err)
		}
		inst.Watches = append(inst.Watches, w)
	}
	return inst, nil
}

func parseWatch(line string) (Watch, error) {
	fields := map[string]string{}
	for _, tok := range strings.Fields(line)[1:] {
		k, v, ok := strings.Cut(tok, ":")
		if !ok {
			continue
		}
		if _, dup := fields[k]; dup {
			return Watch{}, fmt.Errorf("duplicate field %q", k)
		}
		fields[k] = v
	}
	var w Watch
	wd, err := wantU(fields, "wd", 32)
	if err != nil {
		return Watch{}, err
	}
	w.WD = int(wd)
	if w.Ino, err = wantU(fields, "ino", 64); err != nil {
		return Watch{}, err
	}
	if w.SDev, err = wantU(fields, "sdev", 32); err != nil {
		return Watch{}, err
	}
	mask, err := wantU(fields, "mask", 32)
	if err != nil {
		return Watch{}, err
	}
	w.Mask = uint32(mask)
	if raw, ok := fields["ignored_mask"]; ok {
		ign, err := strconv.ParseUint(raw, 16, 32)
		if err != nil {
			return Watch{}, fmt.Errorf("ignored_mask %q is not hexadecimal", raw)
		}
		w.IgnoredMask = uint32(ign)
	}
	return w, nil
}

func wantU(fields map[string]string, key string, bits int) (uint64, error) {
	raw, ok := fields[key]
	if !ok {
		return 0, fmt.Errorf("missing field %q", key)
	}
	v, err := strconv.ParseUint(raw, 16, bits)
	if err != nil {
		return 0, fmt.Errorf("field %q is not hexadecimal: %q", key, raw)
	}
	return v, nil
}
