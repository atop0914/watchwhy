// Package jsonschema checks that the documented JSON shape and the Go struct
// that produces it say the same thing.
//
// A schema document is prose plus one machine-read table between two HTML
// comment markers. The checker reflects over the report struct, flattens it to
// JSON paths (including nested structs, pointers and slice elements), and
// compares the two sets in both directions: a struct field with no row is an
// undocumented field, and a row with no field is documentation of something
// that will never be emitted. Either is an error.
//
// It fails closed. A missing document, an unreadable one, missing markers, an
// empty table, a malformed row, a duplicate path, a type or nullability
// mismatch, an untagged field or an unsupported kind all return an error — the
// one thing it must never do is find zero rows and report the document clean.
package jsonschema

import (
	"fmt"
	"io/fs"
	"reflect"
	"regexp"
	"sort"
	"strings"
)

const (
	startMarker = "<!-- schema-table:start -->"
	endMarker   = "<!-- schema-table:end -->"
)

var (
	pathPattern    = regexp.MustCompile(`^[a-z][a-z0-9_]*(\[\])?(\.[a-z][a-z0-9_]*(\[\])?)*$`)
	tagNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	separatorCell  = regexp.MustCompile(`^:?-{3,}:?$`)
	knownTypes     = map[string]bool{
		"integer": true, "string": true, "boolean": true, "object": true,
		"array<object>": true, "array<string>": true, "array<integer>": true,
	}
)

// Row is one documented field of the JSON document.
type Row struct {
	Path      string
	Type      string
	Nullable  bool
	Semantics string
}

// Field is one field found by reflection.
type Field struct {
	Path     string
	Type     string
	Nullable bool
}

// ParseDocument reads the schema table between the markers. Every line inside
// the marked region must be the header, the separator or a four-cell row: a
// pipe inside a cell splits it into a fifth cell and is rejected instead of
// being silently absorbed into a neighbour.
func ParseDocument(doc string) ([]Row, error) {
	lines := strings.Split(doc, "\n")
	start, end := -1, -1
	for i, line := range lines {
		switch strings.TrimSpace(line) {
		case startMarker:
			if start >= 0 {
				return nil, fmt.Errorf("schema document has more than one %s marker", startMarker)
			}
			start = i
		case endMarker:
			if end >= 0 {
				return nil, fmt.Errorf("schema document has more than one %s marker", endMarker)
			}
			end = i
		}
	}
	if start < 0 || end < 0 {
		return nil, fmt.Errorf("schema document is missing the %s / %s marked table", startMarker, endMarker)
	}
	if end <= start {
		return nil, fmt.Errorf("schema document has the end marker before the start marker")
	}

	type tableLine struct {
		number int
		cells  []string
	}
	var table []tableLine
	for i := start + 1; i < end; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		cells, err := splitRow(trimmed)
		if err != nil {
			return nil, fmt.Errorf("schema table line %d: %w", i+1, err)
		}
		table = append(table, tableLine{number: i + 1, cells: cells})
	}
	if len(table) < 3 {
		return nil, fmt.Errorf("schema table is empty or incomplete: %d line(s), need a header, a separator and at least one row", len(table))
	}
	header := table[0].cells
	wantHeader := []string{"JSON path", "Type", "Nullable", "Semantics"}
	for i, h := range wantHeader {
		if header[i] != h {
			return nil, fmt.Errorf("schema table header cell %d is %q, want %q", i+1, header[i], h)
		}
	}
	for i, cell := range table[1].cells {
		if !separatorCell.MatchString(cell) {
			return nil, fmt.Errorf("schema table line %d is not a separator row (cell %d = %q)", table[1].number, i+1, cell)
		}
	}

	rows := make([]Row, 0, len(table)-2)
	seen := make(map[string]bool, len(table)-2)
	for _, tl := range table[2:] {
		path := unquoteCode(tl.cells[0])
		if !pathPattern.MatchString(path) {
			return nil, fmt.Errorf("schema table line %d: %q is not a JSON path", tl.number, path)
		}
		if seen[path] {
			return nil, fmt.Errorf("schema table line %d: duplicate row for %q", tl.number, path)
		}
		seen[path] = true
		typ := unquoteCode(tl.cells[1])
		if !knownTypes[typ] {
			return nil, fmt.Errorf("schema table line %d: unknown type %q for %s", tl.number, typ, path)
		}
		var nullable bool
		switch tl.cells[2] {
		case "yes":
			nullable = true
		case "no":
			nullable = false
		default:
			return nil, fmt.Errorf("schema table line %d: Nullable for %s is %q, want yes or no", tl.number, path, tl.cells[2])
		}
		if tl.cells[3] == "" {
			return nil, fmt.Errorf("schema table line %d: semantics for %s is empty", tl.number, path)
		}
		rows = append(rows, Row{Path: path, Type: typ, Nullable: nullable, Semantics: tl.cells[3]})
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("schema table is empty")
	}
	return rows, nil
}

// splitRow splits one markdown table row into exactly four trimmed cells. A
// cell containing a pipe produces more cells and is an error: this table's
// syntax forbids pipes inside cells so a code span cannot reshape a row.
func splitRow(line string) ([]string, error) {
	if !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
		return nil, fmt.Errorf("not a table row: %q", line)
	}
	raw := strings.Split(line, "|")
	if len(raw) != 6 {
		return nil, fmt.Errorf("row has %d cell(s), want 4 (cells must not contain |)", len(raw)-2)
	}
	out := make([]string, 4)
	for i := 0; i < 4; i++ {
		out[i] = strings.TrimSpace(raw[i+1])
	}
	return out, nil
}

func unquoteCode(s string) string {
	if len(s) >= 2 && strings.HasPrefix(s, "`") && strings.HasSuffix(s, "`") {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

// Fields flattens a JSON-report struct to its leaf and container paths.
func Fields(t reflect.Type) ([]Field, error) {
	if t == nil || t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("jsonschema: %v is not a struct type", t)
	}
	var out []Field
	seen := map[string]bool{}
	if err := walkStruct(t, "", &out, seen); err != nil {
		return nil, err
	}
	return out, nil
}

func walkStruct(t reflect.Type, prefix string, out *[]Field, seen map[string]bool) error {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" {
			return fmt.Errorf("jsonschema: %s.%s is unexported", t.Name(), f.Name)
		}
		tag := f.Tag.Get("json")
		if tag == "" {
			return fmt.Errorf("jsonschema: %s.%s has no json tag", t.Name(), f.Name)
		}
		parts := strings.Split(tag, ",")
		if parts[0] == "" || parts[0] == "-" {
			return fmt.Errorf("jsonschema: %s.%s has json tag %q, want an explicit field name", t.Name(), f.Name, tag)
		}
		if len(parts) > 1 {
			return fmt.Errorf("jsonschema: %s.%s has json tag options %q; presence and null must be explicit, not omitempty", t.Name(), f.Name, tag)
		}
		if !tagNamePattern.MatchString(parts[0]) {
			return fmt.Errorf("jsonschema: %s.%s has invalid json name %q", t.Name(), f.Name, parts[0])
		}
		path := parts[0]
		if prefix != "" {
			path = prefix + "." + path
		}
		if seen[path] {
			return fmt.Errorf("jsonschema: duplicate json path %s", path)
		}
		seen[path] = true
		if err := emitType(f.Type, path, out, seen); err != nil {
			return fmt.Errorf("jsonschema: %s.%s: %w", t.Name(), f.Name, err)
		}
	}
	return nil
}

func emitType(t reflect.Type, path string, out *[]Field, seen map[string]bool) error {
	nullable := false
	if t.Kind() == reflect.Pointer {
		nullable = true
		t = t.Elem()
		if t.Kind() == reflect.Pointer {
			return fmt.Errorf("pointer to pointer is not supported")
		}
	}
	switch t.Kind() {
	case reflect.Struct:
		*out = append(*out, Field{Path: path, Type: "object", Nullable: nullable})
		if err := walkStruct(t, path, out, seen); err != nil {
			return err
		}
		return nil
	case reflect.Slice:
		if nullable {
			return fmt.Errorf("pointer to slice is not supported")
		}
		elem := t.Elem()
		if elem.Kind() == reflect.Pointer {
			return fmt.Errorf("slice of pointers is not supported")
		}
		if elem.Kind() == reflect.Struct {
			*out = append(*out, Field{Path: path, Type: "array<object>"})
			if err := walkStruct(elem, path+"[]", out, seen); err != nil {
				return err
			}
			return nil
		}
		name, err := scalarName(elem.Kind())
		if err != nil {
			return err
		}
		*out = append(*out, Field{Path: path, Type: "array<" + name + ">"})
		return nil
	default:
		name, err := scalarName(t.Kind())
		if err != nil {
			return err
		}
		*out = append(*out, Field{Path: path, Type: name, Nullable: nullable})
		return nil
	}
}

func scalarName(k reflect.Kind) (string, error) {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer", nil
	case reflect.Bool:
		return "boolean", nil
	case reflect.String:
		return "string", nil
	}
	return "", fmt.Errorf("unsupported kind %s", k)
}

// Check compares the reflected struct shape with the table parsed from doc.
func Check(t reflect.Type, doc string) error {
	rows, err := ParseDocument(doc)
	if err != nil {
		return err
	}
	fields, err := Fields(t)
	if err != nil {
		return err
	}
	docByPath := make(map[string]Row, len(rows))
	for _, r := range rows {
		docByPath[r.Path] = r
	}
	fieldByPath := make(map[string]Field, len(fields))
	var problems []string
	for _, f := range fields {
		fieldByPath[f.Path] = f
		r, ok := docByPath[f.Path]
		if !ok {
			problems = append(problems, fmt.Sprintf("field %s (%s) is not documented", f.Path, f.Type))
			continue
		}
		if r.Type != f.Type {
			problems = append(problems, fmt.Sprintf("field %s: documented type %s, struct has %s", f.Path, r.Type, f.Type))
		}
		if r.Nullable != f.Nullable {
			problems = append(problems, fmt.Sprintf("field %s: documented nullable=%t, struct has nullable=%t", f.Path, r.Nullable, f.Nullable))
		}
	}
	for _, r := range rows {
		if _, ok := fieldByPath[r.Path]; !ok {
			problems = append(problems, fmt.Sprintf("row %s does not correspond to any field in %s", r.Path, t))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("jsonschema: document does not match %s:\n  %s", t, strings.Join(problems, "\n  "))
	}
	return nil
}

// CheckFS reads the document from an fs and checks it. A missing or unreadable
// document is an error, never an empty table that passes.
func CheckFS(t reflect.Type, fsys fs.FS, name string) error {
	if fsys == nil {
		return fmt.Errorf("jsonschema: nil filesystem for %q", name)
	}
	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return fmt.Errorf("jsonschema: cannot read schema document %q: %w", name, err)
	}
	return Check(t, string(raw))
}
