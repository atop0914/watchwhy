package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/atop0914/watchwhy/internal/jsonreport"
	"github.com/atop0914/watchwhy/internal/limits"
	"github.com/atop0914/watchwhy/internal/procscan"
	"github.com/atop0914/watchwhy/internal/want"
)

// maxUID is the largest value a Linux uid_t holds. A number above it names no
// account, and accepting it would print a whole-looking ledger of zeroes for a
// UID that cannot exist.
const maxUID = 1<<32 - 1

// parseUIDList reads the -uids list: comma-separated decimal UIDs. Every entry
// must be non-empty ASCII digits inside the uid_t range — a sign, a hex prefix
// or a blank entry is a usage error, not something to skip, because dropping
// the part a user got wrong would silently answer about a different list.
// The result is sorted ascending and deduplicated: the same set of UIDs gives
// the same report regardless of the order or repetition it was typed in.
func parseUIDList(list string) ([]int, error) {
	if strings.TrimSpace(list) == "" {
		return nil, errors.New("is empty: give a comma-separated list of UIDs")
	}
	seen := make(map[int]bool)
	out := make([]int, 0, strings.Count(list, ",")+1)
	for _, raw := range strings.Split(list, ",") {
		item := strings.TrimSpace(raw)
		if item == "" {
			return nil, fmt.Errorf("has an empty entry in %q", list)
		}
		for i := 0; i < len(item); i++ {
			if item[i] < '0' || item[i] > '9' {
				return nil, fmt.Errorf("%q is not a UID (decimal digits only) in %q", item, list)
			}
		}
		n, err := strconv.ParseUint(item, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("%q is outside 0..%d in %q", item, maxUID, list)
		}
		uid := int(n)
		if seen[uid] {
			continue
		}
		seen[uid] = true
		out = append(out, uid)
	}
	sort.Ints(out)
	return out, nil
}

// rowResult is one UID's measurement and the exit code its report earns on its
// own: the code a single-UID run of the same fixture would return.
type rowResult struct {
	uid  int
	scan procscan.Result
	view view
	exit int
}

// rowExit is the exit code of one report, unchanged from the single-UID rule:
// -want owns the code when it was asked, otherwise an unreadable limit, an
// incomplete scan or an incomplete path search makes the report 3, and a whole
// report is 0. 1 only ever comes from a blocked -want.
func rowExit(lim limits.Limits, scan procscan.Result, verdict *want.Verdict, pv *pathsView) int {
	if verdict != nil {
		return wantExit(*verdict)
	}
	if !lim.AllKnown() || !scan.Complete() {
		return exitIncomplete
	}
	if pv != nil && pv.incomplete() {
		return exitIncomplete
	}
	return exitOK
}

// combineExit is the batch exit code: the most severe per-UID answer wins, so
// one UID's good news cannot hide another's bad news. Only the three report
// codes can reach it; a usage error (2) is rejected before any UID is measured.
// The order is spelled out: incomplete (3) outranks blocked (1), which outranks
// whole (0).
func combineExit(codes []int) int {
	worst := exitOK
	for _, code := range codes {
		switch code {
		case exitIncomplete:
			worst = exitIncomplete
		case exitNo:
			if worst != exitIncomplete {
				worst = exitNo
			}
		}
	}
	return worst
}

// writeJSONLines writes one complete document per line (NDJSON). Every line
// carries schema_version, uid and every top-level key, so a consumer can parse
// any line alone; there is no enclosing array and no shared state. Each Encode
// is checked: a stream that failed after the first line must not exit 0, because
// a pipeline would take the cut-off stream for the whole batch.
func writeJSONLines(w io.Writer, reps []jsonreport.Report) error {
	enc := json.NewEncoder(w)
	for _, rep := range reps {
		if err := enc.Encode(rep); err != nil {
			return fmt.Errorf("write JSON report for uid %d: %w", rep.UID, err)
		}
	}
	return nil
}
