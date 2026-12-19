//go:build linux

package procscan

import (
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/atop0914/watchwhy/internal/fdinfo"
)

// devicePairs is the domain of a Linux dev_t: 12 major bits and 20 minor bits.
// The shared helpers newEncodeDev (glibc's wide stat layout) and mkDev (the
// kernel's MKDEV) are the definitions from target_test.go, deliberately not a
// second copy of KernelDev: a property checked against the conversion itself
// would pass for any conversion.
type devicePair struct {
	major, minor uint64
}

func validDevicePairs(iterations int, seed int64) []devicePair {
	pairs := []devicePair{
		{0, 0},
		{0, 79},  // overlayfs in the container
		{0, 149}, // tmpfs in the container
		{0, 255}, // last minor whose two encodings coincide for major 0
		{0, 256}, // first minor that moves past bit 12
		{0, 0xfffff},
		{1, 0},
		{8, 1},     // ext4 home
		{258, 193}, // GitHub runner /tmp: 0x102c1 vs 0x102000c1
		{258, 300}, // major and minor both above 8 bits
		{4095, 0},
		{4095, 0xfffff}, // 0xffffffff: both fields saturated
		{0xfff, 0xfff00},
	}
	rng := rand.New(rand.NewSource(seed))
	for i := 0; i < iterations; i++ {
		pairs = append(pairs, devicePair{
			major: uint64(rng.Intn(1 << 12)),
			minor: uint64(rng.Intn(1 << 20)),
		})
	}
	return pairs
}

// TestDeviceEncodingRoundTripsForValidDevices: for every valid (major, minor),
// decoding the kernel's normalised value must return the same pair, and the
// normalised value must be exactly MKDEV. This is the full round trip
// SplitDev(KernelDev(newEncodeDev(major, minor))) == (major, minor).
func TestDeviceEncodingRoundTripsForValidDevices(t *testing.T) {
	for _, tc := range validDevicePairs(2000, 20261219) {
		statDev := newEncodeDev(tc.major, tc.minor)
		kernel := KernelDev(statDev)
		want := mkDev(tc.major, tc.minor)
		if kernel != want {
			t.Fatalf("%d:%d: stat %#x -> KernelDev %#x, want MKDEV %#x", tc.major, tc.minor, statDev, kernel, want)
		}
		if kernel > math.MaxUint32 {
			t.Fatalf("%d:%d: KernelDev produced %#x, which does not fit the 32-bit fdinfo sdev field", tc.major, tc.minor, kernel)
		}
		major, minor := fdinfo.SplitDev(kernel)
		if uint64(major) != tc.major || uint64(minor) != tc.minor {
			t.Fatalf("%d:%d: SplitDev(KernelDev(...)) = %d:%d; the round trip changed the device", tc.major, tc.minor, major, minor)
		}
	}
}

// TestKernelDevStaysWithinFdinfoFieldForAny64BitInput closes the other side of
// the round trip: stat's parameter is a 64-bit word, and the value the parser
// reads from fdinfo is 32 bits. Whatever bits the input carries — including the
// legacy gnu_dev high-major bits near the top of the word — the result must
// stay inside the field, and bits above bit 31 must not change the answer.
func TestKernelDevStaysWithinFdinfoFieldForAny64BitInput(t *testing.T) {
	inputs := []uint64{
		0,
		1,
		0xff,
		0x100,
		0x102c1,
		0xffffffff,
		1 << 32,
		1 << 44, // first bit of the legacy high-major layout
		^uint64(0),
		^uint64(0) >> 1,
		newEncodeDev(0x1000, 0x123),    // major above 12 bits
		newEncodeDev(0x12345, 0xabcde), // both fields large
	}
	rng := rand.New(rand.NewSource(20261220))
	for i := 0; i < 2000; i++ {
		inputs = append(inputs, rng.Uint64())
	}
	for _, statDev := range inputs {
		got := KernelDev(statDev)
		if got > math.MaxUint32 {
			t.Fatalf("KernelDev(%#x) = %#x: result is above 2^32 and can never match a parsed sdev", statDev, got)
		}
		if low := KernelDev(statDev & 0xffffffff); got != low {
			t.Fatalf("KernelDev(%#x) = %#x, but the low 32 bits alone give %#x: high bits leaked into the 32-bit sdev", statDev, got, low)
		}
	}
	// Reverse: a legacy huge-major word must not turn into a made-up device.
	if got := KernelDev(1 << 44); got != 0 {
		t.Fatalf("KernelDev(1<<44) = %#x, want 0: bits outside Linux's dev_t must not become a device", got)
	}
}

// TestFdinfoHexMatchesKernelDevOfTheStatDevice ties the conversion to the text
// the parser actually sees: for each device, fdinfo prints sdev in hex, and
// parsing a row printed with that hex must yield exactly KernelDev(statDev).
// The 258:193 row is the GitHub runner case, and it asserts the raw stat value
// differs from the printed sdev — that difference is the bug being prevented.
func TestFdinfoHexMatchesKernelDevOfTheStatDevice(t *testing.T) {
	cases := []struct {
		name         string
		major, minor uint64
		statHex      string
		sdevHex      string
		rawDiffers   bool
	}{
		{"overlay", 0, 79, "4f", "4f", false},
		{"tmpfs", 0, 149, "95", "95", false},
		{"ext4-home", 8, 1, "801", "800001", true},
		{"runner-tmp", 258, 193, "102c1", "102000c1", true},
		{"minor-over-8-bits", 258, 300, "11022c", "1020012c", true},
		{"minor-256", 0, 256, "100000", "100", true},
		{"max-device", 0xfff, 0xfffff, "ffffffff", "ffffffff", false},
	}
	for _, tc := range cases {
		statDev := newEncodeDev(tc.major, tc.minor)
		if got := fmt.Sprintf("%x", statDev); got != tc.statHex {
			t.Fatalf("%s: stat dev = %#x (%s), want %s", tc.name, statDev, got, tc.statHex)
		}
		kernel := KernelDev(statDev)
		if got := fmt.Sprintf("%x", kernel); got != tc.sdevHex {
			t.Fatalf("%s: KernelDev = %#x (%s), want the fdinfo sdev %s", tc.name, kernel, got, tc.sdevHex)
		}
		if differs := statDev != kernel; differs != tc.rawDiffers {
			t.Fatalf("%s: raw stat %#x vs sdev %#x, expected raw values to differ = %v", tc.name, statDev, kernel, tc.rawDiffers)
		}
		line := fmt.Sprintf("inotify wd:1 ino:1 sdev:%s mask:1 ignored_mask:0\n", tc.sdevHex)
		inst, err := fdinfo.Parse(4, line)
		if err != nil {
			t.Fatalf("%s: parsing the printed row %q: %v", tc.name, line, err)
		}
		if len(inst.Watches) != 1 {
			t.Fatalf("%s: parsed %d watches from %q, want 1", tc.name, len(inst.Watches), line)
		}
		if inst.Watches[0].SDev != kernel {
			t.Fatalf("%s: parsed sdev %#x, KernelDev(statDev) is %#x", tc.name, inst.Watches[0].SDev, kernel)
		}
	}
}
