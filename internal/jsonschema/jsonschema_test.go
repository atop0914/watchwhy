package jsonschema_test

import (
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/atop0914/watchwhy/docs"
	"github.com/atop0914/watchwhy/internal/jsonreport"
	"github.com/atop0914/watchwhy/internal/jsonschema"
)

func reportType() reflect.Type {
	return reflect.TypeFor[jsonreport.Report]()
}

func repositoryDoc(t *testing.T) string {
	t.Helper()
	raw, err := fs.ReadFile(docs.Files, "json-schema.md")
	if err != nil {
		t.Fatalf("embedded schema document is unreadable: %v", err)
	}
	return string(raw)
}

// TestRepositoryDocumentMatchesReport is the positive half of the gate: the
// real docs/json-schema.md must describe every field of jsonreport.Report and
// nothing else. It is the test make docs-check runs by name.
func TestRepositoryDocumentMatchesReport(t *testing.T) {
	if err := jsonschema.CheckFS(reportType(), docs.Files, "json-schema.md"); err != nil {
		t.Fatalf("docs/json-schema.md does not match jsonreport.Report:\n%v", err)
	}
}

// TestDocumentGateRejectsEveryKindOfDrift is the fail-closed half: taking the
// real document and breaking one thing must always produce an error, never an
// empty comparison that passes.
func TestDocumentGateRejectsEveryKindOfDrift(t *testing.T) {
	good := repositoryDoc(t)
	if err := jsonschema.Check(reportType(), good); err != nil {
		t.Fatalf("control: real document must pass: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(string) string
		want   string
	}{
		{
			name: "missing field row",
			mutate: func(doc string) string {
				return strings.Replace(doc,
					"| `ledger.holders_hidden` | `integer` | no |",
					"| `ledger.removed_row` | `integer` | no |", 1)
			},
			want: "ledger.holders_hidden",
		},
		{
			name: "extra undocumented row",
			mutate: func(doc string) string {
				return strings.Replace(doc, "<!-- schema-table:end -->",
					"| `ledger.invented` | `integer` | no | not a field. |\n<!-- schema-table:end -->", 1)
			},
			want: "ledger.invented",
		},
		{
			name: "type mismatch",
			mutate: func(doc string) string {
				return strings.Replace(doc,
					"| `schema_version` | `integer` | no |",
					"| `schema_version` | `string` | no |", 1)
			},
			want: "schema_version",
		},
		{
			name: "nullability mismatch",
			mutate: func(doc string) string {
				return strings.Replace(doc,
					"| `want` | `object` | yes |",
					"| `want` | `object` | no |", 1)
			},
			want: "nullable",
		},
		{
			name: "pipe inside a cell splits the row",
			mutate: func(doc string) string {
				return strings.Replace(doc, "<!-- schema-table:end -->",
					"| `ledger.bad|pipe` | `integer` | no | cell with pipe. |\n<!-- schema-table:end -->", 1)
			},
			want: "must not contain",
		},
		{
			name: "missing end marker",
			mutate: func(doc string) string {
				return strings.Replace(doc, "<!-- schema-table:end -->", "", 1)
			},
			want: "missing",
		},
		{
			name: "empty semantics cell",
			mutate: func(doc string) string {
				return strings.Replace(doc,
					"| `uid` | `integer` | no | The subject UID the ledger was measured for. |",
					"| `uid` | `integer` | no |  |", 1)
			},
			want: "semantics",
		},
		{
			name: "invalid JSON path",
			mutate: func(doc string) string {
				return strings.Replace(doc,
					"| `uid` | `integer` | no |",
					"| `Bad.Path` | `integer` | no |", 1)
			},
			want: "not a JSON path",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := jsonschema.Check(reportType(), c.mutate(good))
			if err == nil {
				t.Fatalf("broken document passed the gate")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// TestEmptyTableAndMissingDocumentFailClosed covers the "zero rows = clean"
// failure mode: a table with only a header and separator, and a filesystem
// with no document at all, must both be errors.
func TestEmptyTableAndMissingDocumentFailClosed(t *testing.T) {
	good := repositoryDoc(t)
	start := strings.Index(good, "<!-- schema-table:start -->")
	end := strings.Index(good, "<!-- schema-table:end -->")
	if start < 0 || end <= start {
		t.Fatalf("real document has no marked table")
	}
	empty := good[:start] + "<!-- schema-table:start -->\n" +
		"| JSON path | Type | Nullable | Semantics |\n|---|---|---|---|\n" +
		good[end:]
	if err := jsonschema.Check(reportType(), empty); err == nil {
		t.Fatalf("an empty schema table passed the gate")
	} else if !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty table error should say empty: %v", err)
	}

	if err := jsonschema.CheckFS(reportType(), fstest.MapFS{}, "json-schema.md"); err == nil {
		t.Fatalf("a missing schema document passed the gate")
	}
	dirOnly := fstest.MapFS{"json-schema.md": &fstest.MapFile{Mode: fs.ModeDir | 0o755}}
	if err := jsonschema.CheckFS(reportType(), dirOnly, "json-schema.md"); err == nil {
		t.Fatalf("an unreadable schema document passed the gate")
	}
	blank := fstest.MapFS{"json-schema.md": &fstest.MapFile{Data: []byte("")}}
	if err := jsonschema.CheckFS(reportType(), blank, "json-schema.md"); err == nil {
		t.Fatalf("a blank schema document passed the gate")
	}
	if err := jsonschema.CheckFS(reportType(), nil, "json-schema.md"); err == nil {
		t.Fatalf("a nil filesystem passed the gate")
	}
}

// TestFieldsRejectsUnsafeStructTags: a field that could silently disappear or
// become null through omitempty cannot be documented truthfully; reflection
// rejects it before comparing.
func TestFieldsRejectsUnsafeStructTags(t *testing.T) {
	type noTag struct {
		Value int
	}
	type omitempty struct {
		Value int `json:"value,omitempty"`
	}
	type hidden struct {
		Value int `json:"-"`
	}
	type pointerSlice struct {
		Values *[]string `json:"values"`
	}
	type badKind struct {
		Values map[string]int `json:"values"`
	}
	for name, typ := range map[string]reflect.Type{
		"no tag":        reflect.TypeFor[noTag](),
		"omitempty":     reflect.TypeFor[omitempty](),
		"ignored field": reflect.TypeFor[hidden](),
		"pointer slice": reflect.TypeFor[pointerSlice](),
		"map":           reflect.TypeFor[badKind](),
		"not a struct":  reflect.TypeFor[int](),
	} {
		if _, err := jsonschema.Fields(typ); err == nil {
			t.Fatalf("%s: struct was accepted, want an error", name)
		}
	}
	// A duplicate JSON name is built with StructOf so go vet cannot reject the
	// test source itself before the checker gets a chance to see it.
	dup := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[int](), Tag: `json:"same"`},
		{Name: "B", Type: reflect.TypeFor[int](), Tag: `json:"same"`},
	})
	if _, err := jsonschema.Fields(dup); err == nil {
		t.Fatalf("duplicate path: struct was accepted, want an error")
	}
}

// TestFieldsFlattensNestedStructsPointersAndSlices checks the reflection side
// on a tiny type so the shape rules are readable in one place.
func TestFieldsFlattensNestedStructsPointersAndSlices(t *testing.T) {
	type inner struct {
		Name string `json:"name"`
	}
	type outer struct {
		ID   int      `json:"id"`
		Opt  *int     `json:"opt"`
		In   inner    `json:"in"`
		OptO *inner   `json:"opt_obj"`
		List []inner  `json:"list"`
		Tags []string `json:"tags"`
	}
	got, err := jsonschema.Fields(reflect.TypeFor[outer]())
	if err != nil {
		t.Fatalf("Fields: %v", err)
	}
	want := []jsonschema.Field{
		{Path: "id", Type: "integer", Nullable: false},
		{Path: "opt", Type: "integer", Nullable: true},
		{Path: "in", Type: "object", Nullable: false},
		{Path: "in.name", Type: "string", Nullable: false},
		{Path: "opt_obj", Type: "object", Nullable: true},
		{Path: "opt_obj.name", Type: "string", Nullable: false},
		{Path: "list", Type: "array<object>", Nullable: false},
		{Path: "list[].name", Type: "string", Nullable: false},
		{Path: "tags", Type: "array<string>", Nullable: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("flattened fields:\n got %+v\nwant %+v", got, want)
	}
}
