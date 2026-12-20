//go:build linux

package procscan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	benchScan   Result
	benchPoints []string
)

// benchProcTree writes a fixture process table: processes PIDs 1000.., each of
// subject uid 4242, each with `instances` inotify descriptors (one real watch
// line each) plus two ordinary descriptors that must be skipped after readlink.
// The fixture is complete by construction, so a scan returning a gap or a
// truncation fails the precondition instead of timing a rejected walk.
func benchProcTree(b *testing.B, processes, instances int) string {
	b.Helper()
	root := b.TempDir()
	for i := 0; i < processes; i++ {
		pid := 1000 + i
		base := filepath.Join(root, fmt.Sprintf("%d", pid))
		for _, sub := range []string{"fd", "fdinfo"} {
			if err := os.MkdirAll(filepath.Join(base, sub), 0o755); err != nil {
				b.Fatalf("mkdir %s: %v", sub, err)
			}
		}
		status := "Name:\tbench\nUid:\t4242\t4242\t4242\t4242\n"
		if err := os.WriteFile(filepath.Join(base, "status"), []byte(status), 0o644); err != nil {
			b.Fatalf("status: %v", err)
		}
		if err := os.WriteFile(filepath.Join(base, "comm"), []byte("bench\n"), 0o644); err != nil {
			b.Fatalf("comm: %v", err)
		}
		fd := 1
		for n := 0; n < instances; n++ {
			name := fmt.Sprintf("%d", fd)
			fd++
			if err := os.Symlink("anon_inode:inotify", filepath.Join(base, "fd", name)); err != nil {
				b.Fatalf("symlink fd/%s: %v", name, err)
			}
			line := fmt.Sprintf("inotify wd:%x ino:%x sdev:%x mask:fff ignored_mask:0\n",
				n+1, 0x1000+pid+n, 0x4f)
			if err := os.WriteFile(filepath.Join(base, "fdinfo", name), []byte(line), 0o644); err != nil {
				b.Fatalf("fdinfo/%s: %v", name, err)
			}
		}
		for n := 0; n < 2; n++ {
			name := fmt.Sprintf("%d", fd)
			fd++
			if err := os.Symlink("/dev/null", filepath.Join(base, "fd", name)); err != nil {
				b.Fatalf("symlink fd/%s: %v", name, err)
			}
			if err := os.WriteFile(filepath.Join(base, "fdinfo", name), []byte("pos:\t0\nflags:\t02\n"), 0o644); err != nil {
				b.Fatalf("fdinfo/%s: %v", name, err)
			}
		}
	}
	return root
}

// BenchmarkScan measures the whole /proc walk against a 64-process fixture
// with two inotify descriptors per process: directory listing, status/comm
// reads, readlink for every descriptor, fdinfo reads and parsing. The
// precondition pins the exact counts and completeness first, and every
// iteration re-checks the counts so a scan that rejected the fixture cannot
// score as a fast one.
func BenchmarkScan(b *testing.B) {
	const (
		processes = 64
		instances = 2
	)
	root := benchProcTree(b, processes, instances)
	want := processes * instances

	first, err := Scan(root, 4242, Options{})
	if err != nil {
		b.Fatalf("precondition: Scan: %v", err)
	}
	if !first.Complete() {
		b.Fatalf("precondition: fixture scan is incomplete: gaps=%d truncations=%d", len(first.Gaps), len(first.Truncations))
	}
	if len(first.Processes) != processes || first.InstanceCount() != want || first.WatchCount() != want {
		b.Fatalf("precondition: got %d processes, %d instances, %d watches; want %d, %d, %d",
			len(first.Processes), first.InstanceCount(), first.WatchCount(), processes, want, want)
	}
	if first.Processes[0].Comm != "bench" {
		b.Fatalf("precondition: comm was not read: %q", first.Processes[0].Comm)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := Scan(root, 4242, Options{})
		if err != nil {
			b.Fatalf("Scan failed on iteration %d: %v", i, err)
		}
		if got.InstanceCount() != want || got.WatchCount() != want {
			b.Fatalf("Scan found %d instances / %d watches on iteration %d, want %d each",
				got.InstanceCount(), got.WatchCount(), i, want)
		}
		benchScan = got
	}
}

// benchMountInfo builds n mountinfo lines; the mount point escapes a space
// (octal 040) the way the kernel does for a directory with a space in its name.
func benchMountInfo(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "22 %d 0:%d / /mnt/disk\\040%d rw,nosuid shared:%d - ext4 /dev/root rw\n",
			i+1, 20+i, i, i)
	}
	return b.String()
}

// BenchmarkMountInfo measures the mount table parser (unescape plus field
// splitting) over 64 lines. The precondition pins the unescaped first and last
// mount points so a parser that returned nothing cannot time as a fast parse.
func BenchmarkMountInfo(b *testing.B) {
	const n = 64
	text := benchMountInfo(n)
	points, err := mountPoints(text)
	if err != nil {
		b.Fatalf("precondition: mountPoints: %v", err)
	}
	if len(points) != n {
		b.Fatalf("precondition: parsed %d mount points, want %d", len(points), n)
	}
	if points[0] != "/mnt/disk 0" || points[n-1] != fmt.Sprintf("/mnt/disk %d", n-1) {
		b.Fatalf("precondition: first=%q last=%q", points[0], points[n-1])
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(text)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := mountPoints(text)
		if err != nil || len(got) != n {
			b.Fatalf("mountPoints rejected the fixture on iteration %d: err=%v n=%d", i, err, len(got))
		}
		benchPoints = got
	}
}
