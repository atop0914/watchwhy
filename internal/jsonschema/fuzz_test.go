package jsonschema_test

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/atop0914/watchwhy/internal/jsonschema"
)

const (
	docStart = "<!-- schema-table:start -->"
	docEnd   = "<!-- schema-table:end -->"
)

// schemaText builds a schema document from table rows using the same markers
// and header the real docs/json-schema.md uses. It is a fixture builder, not a
// validator: the document still has to pass ParseDocument.
func schemaText(rows ...string) string {
	lines := []string{
		"# schema",
		"",
		docStart,
		"| JSON path | Type | Nullable | Semantics |",
		"|---|---|---|---|",
	}
	lines = append(lines, rows...)
	lines = append(lines, docEnd, "")
	return strings.Join(lines, "\n")
}

var (
	fuzzDocumentSeeds = []string{
		schemaText(
			"| `schema_version` | integer | no | monotonic schema version |",
			"| `ledger.holders` | array<object> | no | one row per holder |",
			"| `ledger.holders[].pid` | integer | no | process id |",
			"| `limits.max_user_watches.known` | boolean | no | whether it was read |",
			"| `limits.note` | string | yes | null when known |",
		),
		strings.ReplaceAll(schemaText("| `a` | integer | no | value |"), "\n", "\r\n"),
		schemaText(), // header and separator only: an empty table, never clean
		docStart + "\n" + docEnd + "\n",
		"\n\n",
		"# no markers here\n| `a` | integer | no | value |\n",
		schemaText("| `a` | integer | no | value |") + "\n" + docStart + "\n" + docEnd + "\n",
		docStart + "\n" + docEnd + "\n" + docStart + "\n" + docEnd + "\n",
		strings.Replace(schemaText("| `a` | integer | no | value |"),
			"| JSON path |", "| Field |", 1),
		strings.Replace(schemaText("| `a` | integer | no | value |"),
			"|---|---|---|---|", "| -- | --- | --- | --- |", 1),
		schemaText("| `a` | integer | no |"),
		schemaText("| `a` | integer | no | value | extra |"),
		schemaText("| `a` | integer | no | left | right |"),
		schemaText("| `a` | float | no | value |"),
		schemaText("| `a` | integer | maybe | value |"),
		schemaText("| `a` | integer | no |  |"),
		schemaText("| `a` | integer | no | first |", "| `a` | string | no | again |"),
		schemaText("| `A` | integer | no | value |"),
		schemaText("| `a-b` | integer | no | value |"),
		schemaText("not a table row"),
		schemaText("| `a` | integer | no | ok |", "| `b` | array<string> | yes | list |"),
		"\x00\xff\xfe",
	}
	typePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\[\])?(\.[a-z][a-z0-9_]*(\[\])?)*$`)
	docTypes    = map[string]bool{
		"integer": true, "string": true, "boolean": true, "object": true,
		"array<object>": true, "array<string>": true, "array<integer>": true,
	}
)

// FuzzParseDocument feeds arbitrary text to the schema table parser. The
// invariants are the fail-closed contract: an error is never accompanied by
// rows, a success is never empty, the returned rows satisfy the four-column
// grammar, no path appears twice, and parsing the same text twice gives the
// same answer. The committed corpus in testdata/fuzz/FuzzParseDocument runs
// under plain `go test` as well.
func FuzzParseDocument(f *testing.F) {
	for _, s := range fuzzDocumentSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, doc string) {
		rows, err := jsonschema.ParseDocument(doc)
		if err != nil {
			if rows != nil {
				t.Fatalf("ParseDocument returned %d row(s) alongside error %q", len(rows), err)
			}
			return
		}
		if len(rows) == 0 {
			t.Fatalf("ParseDocument accepted a document with no rows; an empty table must fail closed")
		}
		seen := make(map[string]bool, len(rows))
		for i, r := range rows {
			if !typePattern.MatchString(r.Path) {
				t.Fatalf("row %d: path %q does not match the documented path grammar", i, r.Path)
			}
			if !docTypes[r.Type] {
				t.Fatalf("row %d (%s): type %q is not one of the documented types", i, r.Path, r.Type)
			}
			if r.Semantics == "" || r.Semantics != strings.TrimSpace(r.Semantics) {
				t.Fatalf("row %d (%s): semantics %q is empty or untrimmed", i, r.Path, r.Semantics)
			}
			if seen[r.Path] {
				t.Fatalf("row %d: duplicate path %q accepted", i, r.Path)
			}
			seen[r.Path] = true
		}
		again, err := jsonschema.ParseDocument(doc)
		if err != nil {
			t.Fatalf("second parse of an accepted document failed: %v", err)
		}
		if !reflect.DeepEqual(rows, again) {
			t.Fatalf("ParseDocument is not deterministic:\nfirst  %+v\nsecond %+v", rows, again)
		}
	})
}
