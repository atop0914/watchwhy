package fdinfo

import (
	"fmt"
	"strings"
	"testing"
)

// benchInstance keeps the parsed result reachable so a compiler cannot delete
// the work being measured.
var benchInstance Instance

// benchFdinfo builds a watch table of n inotify lines in the kernel's format.
// Every field is a fixed-width hexadecimal word, as printed by the kernel's
// seq_file; the sizes are the ones the parser accepts (wd and sdev 32-bit,
// ino 64-bit, mask 32-bit).
func benchFdinfo(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "inotify wd:%x ino:%x sdev:%x mask:fff ignored_mask:0\n",
			i+1, 0x10000+i, 0x4f)
	}
	return b.String()
}

// BenchmarkParse measures the fdinfo parser over a one-watch descriptor and a
// 64-watch descriptor: the first is what most descriptors of an idle watcher
// look like, the second is closer to a build tool's directory tree. The
// precondition asserts that the input really parses to the expected watches
// before the timer starts, and each iteration re-checks that the parse was not
// silently rejected — otherwise "returns an error immediately" would be the
// fastest answer in the table.
func BenchmarkParse(b *testing.B) {
	for _, n := range []int{1, 64} {
		b.Run(fmt.Sprintf("%d-watch", n), func(b *testing.B) {
			text := benchFdinfo(n)
			inst, err := Parse(7, text)
			if err != nil {
				b.Fatalf("precondition: Parse rejected the fixture: %v", err)
			}
			if len(inst.Watches) != n {
				b.Fatalf("precondition: parsed %d watches, want %d", len(inst.Watches), n)
			}
			first, last := inst.Watches[0], inst.Watches[n-1]
			if first.WD != 1 || first.SDev != 0x4f || first.Mask != 0xfff {
				b.Fatalf("precondition: first watch is %+v", first)
			}
			if uint64(last.WD) != uint64(n) || last.Ino != 0x10000+uint64(n-1) {
				b.Fatalf("precondition: last watch is %+v", last)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(text)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got, err := Parse(7, text)
				if err != nil || len(got.Watches) != n {
					b.Fatalf("Parse rejected the fixture on iteration %d: err=%v watches=%d", i, err, len(got.Watches))
				}
				benchInstance = got
			}
		})
	}
}
