package procscan

import (
	"strings"
	"testing"

	"github.com/atop0914/watchwhy/internal/fdinfo"
)

func TestMountPointsReadsTheFifthField(t *testing.T) {
	// A real mountinfo line has more fields than the ones we read, and the ones
	// after the mount point are optional tags and then a "-" separator. Reading
	// by position is the only way to survive that.
	text := strings.Join([]string{
		`22 1 0:21 / /proc rw,nosuid,nodev,noexec,relatime shared:5 - proc proc rw`,
		`36 35 98:0 /mnt1 /media/My\040Disk rw,noatime master:1 - ext3 /dev/root rw,errors=continue`,
		`44 35 0:79 / / rw,relatime - overlay overlay rw,lowerdir=/a:/b`,
		"",
	}, "\n")
	got, err := mountPoints(text)
	if err != nil {
		t.Fatalf("mountPoints: %v", err)
	}
	want := []string{"/proc", "/media/My Disk", "/"}
	if len(got) != len(want) {
		t.Fatalf("mount points = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("mount point %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// A line we cannot read makes the whole table fail. Shortening the list instead
// would drop a mount from the search, and every inode on it would then be
// reported as having no name — a definite-looking answer produced by a parse
// error.
func TestShortMountInfoLineFailsInsteadOfShortening(t *testing.T) {
	_, err := mountPoints("22 1 /proc\n")
	if err == nil {
		t.Fatal("a three-field line was accepted; the root list would be silently short")
	}
	if !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("error does not name the line: %v", err)
	}
}

func TestUnescapeOctal(t *testing.T) {
	cases := []struct{ in, want string }{
		{`/plain`, `/plain`},
		{`/media/My\040Disk`, `/media/My Disk`},
		{`/a\011b`, "/a\tb"},
		// One backslash in the name, escaped by the kernel as \134: the input
		// text holds a single backslash, and the output must hold one too.
		{`/a\134b`, `/a\b`},
		// Not a full escape: the kernel only writes three digits, so a short
		// sequence is a literal backslash and must stay one.
		{`/a\04`, `/a\04`},
		{`/a\`, `/a\`},
		// Out of range for a byte: keep the text rather than wrapping.
		{`/a\777`, `/a\777`},
	}
	for _, c := range cases {
		if got := unescapeOctal(c.in); got != c.want {
			t.Fatalf("unescapeOctal(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestKeysOfDeduplicatesInodesAndSortsThem(t *testing.T) {
	scan := Result{
		UID: 1000,
		Processes: []Process{
			{PID: 200, Instances: []Instance{
				{FD: 4, Watches: []fdinfo.Watch{{SDev: 0x4f, Ino: 9}, {SDev: 0x4f, Ino: 3}}},
			}},
			// The same inode watched by another process: one question, not two.
			{PID: 100, Instances: []Instance{
				{FD: 7, Watches: []fdinfo.Watch{{SDev: 0x4f, Ino: 9}}},
				// Same inode number, different device: a different inode.
				{FD: 8, Watches: []fdinfo.Watch{{SDev: 0x5a, Ino: 9}}},
			}},
		},
	}
	got := KeysOf(scan)
	want := []Key{{Dev: 0x4f, Ino: 3}, {Dev: 0x4f, Ino: 9}, {Dev: 0x5a, Ino: 9}}
	if len(got) != len(want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("key %d = %v, want %v (order must be stable)", i, got[i], want[i])
		}
	}
}

func TestNamesPutRealEntriesBeforeLinks(t *testing.T) {
	k := Key{Dev: 1, Ino: 2}
	w := Walk{Findings: map[Key][]Found{
		k: {
			{Path: "/z/link", Evidence: EvidenceResolved},
			{Path: "/z/b", Evidence: EvidenceDirect},
			{Path: "/z/a", Evidence: EvidenceDirect},
		},
	}}
	got := w.Names(k)
	want := []string{"/z/a", "/z/b", "/z/link"}
	for i := range want {
		if got[i].Path != want[i] {
			t.Fatalf("name %d = %q, want %q (direct first, then by path)", i, got[i].Path, want[i])
		}
	}
}

// A refusal and a disappearance are counted apart. A file that was deleted while
// we walked past is churn, not a permission problem, and reporting it as one
// would teach the reader to ignore the word "denied".
func TestRefusalsAndDisappearancesAreCountedApart(t *testing.T) {
	w := Walk{Blind: []BlindSpot{
		{Path: "/root", Denied: true, Reason: "permission denied"},
		{Path: "/tmp/gone1", Reason: "no such file or directory"},
		{Path: "/tmp/gone2", Reason: "no such file or directory"},
	}}
	if got := w.Denied(); got != 1 {
		t.Fatalf("denied = %d, want 1", got)
	}
	if got := w.Vanished(); got != 2 {
		t.Fatalf("vanished = %d, want 2", got)
	}
}
