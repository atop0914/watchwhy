package fdinfo

import (
	"strings"
	"testing"
)

// realLine is copied from /proc/self/fdinfo on a 6.x kernel, with the long
// f_handle shortened. The parser must not care about f_handle at all: it varies
// by filesystem and carries nothing we can use.
const realLine = "inotify wd:1 ino:87460 sdev:4f mask:fff ignored_mask:0 fhandle-bytes:8 fhandle-type:1 f_handle:00ff"

func TestParseRealLine(t *testing.T) {
	text := "pos:\t0\nflags:\t02000000\nmnt_id:\t17\nino:\t44\n" + realLine + "\n"
	inst, err := Parse(7, text)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if inst.FD != 7 {
		t.Fatalf("FD = %d, want 7", inst.FD)
	}
	if len(inst.Watches) != 1 {
		t.Fatalf("watches = %d, want 1", len(inst.Watches))
	}
	w := inst.Watches[0]
	if w.WD != 1 || w.Ino != 0x87460 || w.SDev != 0x4f || w.Mask != 0xfff || w.IgnoredMask != 0 {
		t.Fatalf("parsed %+v, want wd=1 ino=87460 sdev=4f mask=fff ignored=0", w)
	}
	major, minor := w.Device()
	if major != 0 || minor != 0x4f {
		t.Fatalf("Device = %d:%d, want 0:79", major, minor)
	}
}

func TestWatchlessDescriptorParsesToNothing(t *testing.T) {
	// This is byte-for-byte what an inotify descriptor with no watches looks
	// like: there is no inotify line at all. The parser must not invent one, and
	// the caller must not read "no lines" as "not inotify" — that distinction
	// belongs to readlink(2).
	inst, err := Parse(9, "pos:\t0\nflags:\t02000000\nmnt_id:\t17\nino:\t44\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(inst.Watches) != 0 {
		t.Fatalf("watches = %d, want 0", len(inst.Watches))
	}
}

func TestMasterDescriptorKeepsItsOwnNumber(t *testing.T) {
	// The fd number comes from the caller, not from the file: fdinfo never says
	// which descriptor it belongs to.
	inst, err := Parse(42, realLine+"\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if inst.FD != 42 {
		t.Fatalf("FD = %d, want 42", inst.FD)
	}
}

func TestSeveralWatchesOnOneDescriptor(t *testing.T) {
	text := "ino:\t44\n" +
		"inotify wd:1 ino:100 sdev:4f mask:1 ignored_mask:0\n" +
		"inotify wd:2 ino:200 sdev:4f mask:2 ignored_mask:0\n" +
		"inotify wd:3 ino:300 sdev:4f mask:4 ignored_mask:8000\n"
	inst, err := Parse(5, text)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(inst.Watches) != 3 {
		t.Fatalf("watches = %d, want 3", len(inst.Watches))
	}
	if inst.Watches[2].IgnoredMask != 0x8000 {
		t.Fatalf("ignored_mask = %x, want 8000", inst.Watches[2].IgnoredMask)
	}
	// Order is the kernel's order; we keep it so two reads can be compared.
	for i, w := range inst.Watches {
		if w.WD != i+1 {
			t.Fatalf("watch %d has wd %d; order was not preserved", i, w.WD)
		}
	}
}

func TestMalformedLineIsAnErrorNotEmptyWatchList(t *testing.T) {
	// Understating usage is the dangerous direction: an unreadable line must
	// make the read fail, so the caller reports a gap instead of fewer watches.
	cases := []struct {
		name string
		line string
		want string
	}{
		{"no mask", "inotify wd:1 ino:100 sdev:4f ignored_mask:0", `missing field "mask"`},
		{"no ino", "inotify wd:1 sdev:4f mask:1", `missing field "ino"`},
		{"bad hex", "inotify wd:zz ino:100 sdev:4f mask:1", `not hexadecimal`},
		{"bad ignored", "inotify wd:1 ino:100 sdev:4f mask:1 ignored_mask:xyz", `not hexadecimal`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(4, tc.line+"\n")
			if err == nil {
				t.Fatalf("accepted %q", tc.line)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to mention %q", err, tc.want)
			}
			// The line number belongs in the message: a fdinfo with six watches
			// where the fourth is broken needs to be findable.
			if !strings.Contains(err.Error(), "line 1") {
				t.Fatalf("error = %q, want a line number", err)
			}
		})
	}
}

func TestDuplicateFieldIsAnError(t *testing.T) {
	// Two masks on one line means we do not understand the format; guessing
	// which one wins would silently pick a number.
	if _, err := Parse(4, "inotify wd:1 ino:100 sdev:4f mask:1 mask:2\n"); err == nil {
		t.Fatal("duplicate field accepted")
	}
}
