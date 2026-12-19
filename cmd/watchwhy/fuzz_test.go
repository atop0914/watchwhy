package main

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// fuzzUIDListSeeds are committed under testdata/fuzz/FuzzParseUIDList so a
// plain `go test` runs them without -fuzz. They cover accepted shapes (single,
// sorted, unsorted, whitespace, leading zeros, the uid_t maximum) and every
// rejected family the flag documents.
var fuzzUIDListSeeds = []string{
	"0",
	"4242",
	"65534,0",
	"1000,0,1000,65534",
	" 7 , 3 ",
	"007,7",
	"4294967295",
	"4294967295,0",
	"",
	"   ",
	"0,",
	",0",
	"0,,1",
	"0, ,1",
	"-1",
	"+5",
	"abc",
	"0x10",
	"1_000",
	"1 2",
	"1\t2",
	"4294967296",
	"0,4294967296",
	"１２",
	"\x00",
	"١٢٣",
	"18446744073709551616",
	"999999999999999999999999999999",
}

// FuzzParseUIDList checks parseUIDList's contract for arbitrary text: no panic,
// an error is never paired with a list, a successful parse is non-empty and
// strictly ascending inside [0, 2^32-1], and the accepted list is idempotent
// under formatting back to CSV and under reordering with a repetition. That
// last pair is the property the batch relies on to print the same report for
// the same set typed in any order.
func FuzzParseUIDList(f *testing.F) {
	for _, s := range fuzzUIDListSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, list string) {
		uids, err := parseUIDList(list)
		if err != nil {
			if uids != nil {
				t.Fatalf("parseUIDList(%q) returned %v alongside error %q", list, uids, err)
			}
			return
		}
		if len(uids) == 0 {
			t.Fatalf("parseUIDList(%q) accepted the list as empty; an empty list must be a usage error", list)
		}
		for i, uid := range uids {
			if uid < 0 || uid > maxUID {
				t.Fatalf("parseUIDList(%q) produced uid %d outside 0..%d", list, uid, maxUID)
			}
			if i > 0 && uid <= uids[i-1] {
				t.Fatalf("parseUIDList(%q) = %v is not strictly ascending (duplicate or unsorted)", list, uids)
			}
		}
		parts := make([]string, len(uids))
		for i, uid := range uids {
			parts[i] = strconv.Itoa(uid)
		}
		formatted := strings.Join(parts, ",")
		again, err := parseUIDList(formatted)
		if err != nil {
			t.Fatalf("parseUIDList(%q) = %v, but formatting it back gave an error: %v", list, uids, err)
		}
		if !reflect.DeepEqual(again, uids) {
			t.Fatalf("parseUIDList(%q) = %v, re-parsing %q gave %v", list, uids, formatted, again)
		}
		if len(uids) > 1 {
			reordered := append([]string{}, parts[1:]...)
			reordered = append(reordered, parts[0], parts[0])
			got, err := parseUIDList(strings.Join(reordered, ","))
			if err != nil {
				t.Fatalf("reordered %v rejected: %v", reordered, err)
			}
			if !reflect.DeepEqual(got, uids) {
				t.Fatalf("parseUIDList(%q) = %v, but the same set reordered/repeated gave %v", list, uids, got)
			}
		}
	})
}

// TestParseUIDListEmbeddedWhitespaceIsRejected: spaces around the list and
// around commas are trimmed (the flag is typed by a person), but a blank or
// tab inside an entry is not a separated pair of UIDs and must not be skipped
// into a shorter list.
func TestParseUIDListEmbeddedWhitespaceIsRejected(t *testing.T) {
	for _, in := range []string{"1 2", "1\t2", "1\u00a02", "1,2 3"} {
		if got, err := parseUIDList(in); err == nil {
			t.Fatalf("parseUIDList(%q) = %v, want an error", in, got)
		}
	}
	got, err := parseUIDList(" 42 ,\t7 ")
	if err != nil {
		t.Fatalf("parseUIDList with surrounding whitespace: %v", err)
	}
	if want := []int{7, 42}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parseUIDList(\" 42 ,\\t7 \") = %v, want %v", got, want)
	}
}
