package entity_test

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func unmarshalDecl(t *testing.T, raw string) (entity.EntityDeclaration, entity.EntityConfig) {
	t.Helper()
	var d entity.EntityDeclaration
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cfg, err := d.Config()
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	return d, cfg
}

func assertZeroDeclOmits(t *testing.T, key string) {
	t.Helper()
	out, err := json.Marshal(entity.EntityDeclaration{
		Name:   "logs",
		Fields: []entity.FieldDeclaration{{Name: "note", Type: "text"}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(out) == 0 || strings.Contains(string(out), key) {
		t.Fatalf("%q present or empty in zero-value JSON: %s", key, out)
	}
}

func TestEntityDeclaration_OwnerFieldRoundTrip(t *testing.T) {
	d, cfg := unmarshalDecl(t, `{"name":"logs","owner_field":"user_id","fields":[{"name":"note","type":"text"}]}`)
	if d.Scope == nil || d.Scope.OwnerField != "user_id" || cfg.Scope.OwnerField != "user_id" {
		t.Fatalf("Scope.OwnerField decl=%#v cfg=%q", d.Scope, cfg.Scope.OwnerField)
	}
}

func TestEntityDeclaration_OmitsEmptyOwnerField(t *testing.T) {
	assertZeroDeclOmits(t, "owner_field")
}

func TestEntityDeclaration_CrossOwnerReadRoundTrip(t *testing.T) {
	d, cfg := unmarshalDecl(t, `{"name":"tickets","owner_field":"user_id","cross_owner_read":"tickets:read:all","fields":[{"name":"subject","type":"text"}]}`)
	if d.Scope == nil || d.Scope.CrossOwnerRead != "tickets:read:all" || cfg.Scope.CrossOwnerRead != "tickets:read:all" {
		t.Fatalf("Scope.CrossOwnerRead decl=%#v cfg=%q", d.Scope, cfg.Scope.CrossOwnerRead)
	}
	assertZeroDeclOmits(t, "cross_owner_read")
}

func TestEntityDeclaration_SearchFieldsRoundTrip(t *testing.T) {
	d, cfg := unmarshalDecl(t, `{"name":"articles","search_fields":["title","body"],"fields":[{"name":"title","type":"string"},{"name":"body","type":"text"}]}`)
	if !slices.Equal(d.SearchFields, []string{"title", "body"}) || !slices.Equal(cfg.SearchFields, []string{"title", "body"}) {
		t.Fatalf("SearchFields decl=%+v cfg=%+v", d.SearchFields, cfg.SearchFields)
	}
	assertZeroDeclOmits(t, "search_fields")
}

func TestDeclarationAccessToConfig(t *testing.T) {
	d, cfg := unmarshalDecl(t, `{"name":"posts","access":{"read":"posts:read","create":"posts:write","update":"posts:write","delete":"posts:admin"},"fields":[{"name":"title","type":"string"}]}`)
	want := entity.AccessControl{Read: "posts:read", Create: "posts:write", Update: "posts:write", Delete: "posts:admin"}
	if d.Exposure == nil || d.Exposure.Access == nil || cfg.Exposure.Access != want {
		t.Fatalf("Exposure.Access decl=%#v cfg=%#v want=%#v", d.Exposure, cfg.Exposure.Access, want)
	}
}

func TestDeclarationAccessOmittedWhenNil(t *testing.T) {
	assertZeroDeclOmits(t, "access")
	d := entity.EntityDeclaration{Name: "posts", Fields: []entity.FieldDeclaration{{Name: "title", Type: "string"}}}
	if cfg, err := d.Config(); err != nil || cfg.Exposure.Access != (entity.AccessControl{}) {
		t.Fatalf("cfg.Exposure.Access=%#v err=%v", cfg.Exposure.Access, err)
	}
}

func queryLikeIDs(t *testing.T, db *sql.DB, cond entity.Condition) []string {
	t.Helper()
	qb := query.Select("id").From("samples").Where("id != $1", "excluded").Order("id", "ASC")
	cond.Apply(qb)
	qb.Where("id != $1", "also-excluded")
	stmt, args := qb.Build()
	rows, err := db.QueryContext(t.Context(), stmt, args...)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func checkLikePatternCase(t *testing.T, db *sql.DB, col entity.StringColumn, pattern string, want []string) {
	t.Helper()
	var complement []string
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "i", "j"} {
		if !slices.Contains(want, id) {
			complement = append(complement, id)
		}
	}
	if got := queryLikeIDs(t, db, col.Like(pattern)); !slices.Equal(got, want) {
		t.Errorf("Like(%q) = %v, want %v", pattern, got, want)
	}
	if got := queryLikeIDs(t, db, col.NotLike(pattern)); !slices.Equal(got, complement) {
		t.Errorf("NotLike(%q) = %v, want %v", pattern, got, complement)
	}
}

func TestTypedLikePatternParity(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		if _, err := db.Exec(`CREATE TABLE samples (id TEXT PRIMARY KEY, "order" TEXT)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO samples (id, "order") VALUES
			('a', 'Alpha'), ('b', 'a_b'), ('c', 'a%b'), ('d', 'aXb'),
			('e', 'Écho'), ('f', 'écho'), ('g', $1), ('h', NULL), ('i', 'a!b'),
			('j', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')`, `a\`); err != nil {
			t.Fatal(err)
		}
		col := entity.NewStringColumn("order")
		for _, tc := range []struct {
			name, pattern string
			want          []string
		}{
			{"ascii-case", "aL%", []string{"a"}},
			{"ascii-alphabet", "abcdefghijklmnopqrstuvwxyz", []string{"j"}},
			{"unicode-case", "É%", []string{"e"}},
			{"unicode-wildcard", "_cho", []string{"e", "f"}},
			{"underscore", `A\_b`, []string{"b"}},
			{"percent", `a\%b`, []string{"c"}},
			{"one-character", "a_b", []string{"b", "c", "d", "i"}},
			{"escaped-backslash", `a\\`, []string{"g"}},
			{"trailing-backslash", `a\`, []string{"g"}},
			{"ordinary-punctuation", "a!b", []string{"i"}},
		} {
			t.Run(tc.name, func(t *testing.T) { checkLikePatternCase(t, db, col, tc.pattern, tc.want) })
		}
	})
}

func TestEntityDeclarationRefusesMalformedGroups(t *testing.T) {
	for raw, want := range map[string]string{
		`{"name":"logs","owner_field":7}`:                               "owner_field",
		`{"name":"logs","scope":{"owner_field":"a"},"owner_field":"b"}`: "owner_field",
		`[]`: "",
	} {
		var d entity.EntityDeclaration
		if err := json.Unmarshal([]byte(raw), &d); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", raw, err, want)
		}
	}
	names := entity.FieldTypeNames()
	if len(names) < 10 || names[0] != "string" || !slices.Contains(names, "timestamp") || slices.Contains(names, "datetime") {
		t.Errorf("FieldTypeNames = %v", names)
	}
}
