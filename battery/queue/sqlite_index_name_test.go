package queue

import (
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func TestSQLiteQueueKeepsReleasedIndexNames(t *testing.T) {
	db := sqltest.OpenMemory(t)
	base := strings.Repeat("q", 45)
	if _, err := NewDBQueue(db, WithTable("main."+base)); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = $1 AND sql IS NOT NULL ORDER BY name`, base)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		base[:30] + "_ca59986d_sequence_claim_idx", // cut and hashed over "main."+base
		base + "_dequeue_idx",
		base + "_lane_idx",
		base + "_sequence_idx",
		base + "_unique_idx",
	}
	if !slices.Equal(got, want) {
		t.Errorf("index names = %q, want the ones earlier releases created, %q", got, want)
	}
}
