package fdinfo

import (
	"math"
	"strings"
	"testing"
)

// fuzzParseSeeds is the hand-picked start of the fuzz corpus. The same inputs
// are committed under testdata/fuzz/FuzzParse so a plain `go test` runs every
// one of them without -fuzz; the fuzzer starts from both sets.
var fuzzParseSeeds = []string{
	// Real captures and valid variations.
	realLine + "\n",
	"pos:\t0\nflags:\t02000000\nmnt_id:\t17\nino:\t44\n" + realLine + "\n" + realLine + "\n",
	"ino:\t44\n",
	"inotify wd:1 ino:100 sdev:4f mask:1\n",
	"inotify wd:1 ino:100 sdev:4f mask:1 ignored_mask:0\n",
	"  inotify wd:1 ino:1 sdev:1 mask:1 ignored_mask:0  \r\n",
	"inotify wd:ffffffff ino:ffffffffffffffff sdev:ffffffff mask:ffffffff ignored_mask:ffffffff\n",
	"inotify wd:1 ino:1 sdev:4f mask:1 extra:thing f_handle:\n",
	strings.Repeat("inotify wd:1 ino:1 sdev:1 mask:1 ignored_mask:0\n", 32),
	// Empty and non-watch input: must parse to nothing, not invent a row.
	"",
	"\n\n",
	"pos:\t0\nflags:\t02000000\n",
	"inotify\n",
	"inotify-ish wd:1 ino:1 sdev:1 mask:1\n",
	"INOTIFY wd:1 ino:1 sdev:1 mask:1\n",
	// Broken watch lines: every one must be an error, never a shorter list.
	"inotify wd:1",
	"inotify wd:1 ino:100 sdev:4f ignored_mask:0\n",
	"inotify wd:1 sdev:4f mask:1\n",
	"inotify wd:zz ino:100 sdev:4f mask:1\n",
	"inotify wd:1 ino:100 sdev:4f mask:1 ignored_mask:xyz\n",
	"inotify wd:1 ino:100 sdev:4f mask:1 mask:2\n",
	"inotify wd:100000000 ino:1 sdev:1 mask:1\n",
	"inotify wd:1 ino:1 sdev:100000000 mask:1\n",
	// A valid row followed by a broken one: an error, not the first watch.
	"inotify wd:1 ino:1 sdev:1 mask:1 ignored_mask:0\ninotify wd:2 ino:2 sdev:1 mask:bad\n",
	// Arbitrary bytes: whitespace, NUL and invalid UTF-8 must not panic.
	"\x00\xff\xfe inotify \x00\x01",
	"inotify wd:1 ino:1 sdev:4f mask:1 ignored_mask:0\r",
}

// FuzzParse feeds arbitrary text to Parse. What it pins is the contract other
// packages rely on: no input panics, an error never leaves a partial instance
// behind, a successful parse returns exactly one watch per `inotify ` line
// (dropping one would understate usage), and every parsed field fits the
// unsigned width the kernel prints and decodes back to its 32-bit sdev.
func FuzzParse(f *testing.F) {
	for _, s := range fuzzParseSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		inst, err := Parse(4, text)
		if err != nil {
			if inst.FD != 0 || len(inst.Watches) != 0 {
				t.Fatalf("Parse returned a partial instance alongside error %q: %+v", err, inst)
			}
			return
		}
		if inst.FD != 4 {
			t.Fatalf("FD = %d, want the caller's 4", inst.FD)
		}
		want := 0
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "inotify ") {
				want++
			}
		}
		if len(inst.Watches) != want {
			t.Fatalf("successful parse returned %d watch(es) for %d inotify line(s)", len(inst.Watches), want)
		}
		for i, w := range inst.Watches {
			if w.WD < 0 || uint64(w.WD) > math.MaxUint32 {
				t.Fatalf("watch %d: wd %d is not a 32-bit unsigned value", i, w.WD)
			}
			if w.SDev > math.MaxUint32 {
				t.Fatalf("watch %d: sdev %#x is wider than the 32-bit field", i, w.SDev)
			}
			major, minor := w.Device()
			if major > 0xfff || minor > 0xfffff {
				t.Fatalf("watch %d: decoded %d:%d is outside 12 major and 20 minor bits", i, major, minor)
			}
			if rebuilt := uint64(major)<<20 | uint64(minor); rebuilt != w.SDev {
				t.Fatalf("watch %d: SplitDev(sdev %#x) re-encodes to %#x", i, w.SDev, rebuilt)
			}
		}
	})
}
