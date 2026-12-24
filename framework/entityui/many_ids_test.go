package entityui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// A bulk delete of more ids than one in-list holds queues every id and
// deletes them all, as a composite key's selection does.
func TestBulkSelectionPastTheInListCap(t *testing.T) {
	const n = filter.MaxINListEntries + 5
	x, mb, policy := newQueuedUI(t, n)
	mb.principal = func(BulkJob) (context.Context, error) { return bulkCtx("u1", policy, "clerk"), nil }
	ids := slices.DeleteFunc(invoiceIDs(t, x), func(id string) bool { return id == "inv-1" })
	if len(ids) != n {
		t.Fatalf("seeded %d drafts, want %d", len(ids), n)
	}
	code, out := postBulk(t, x, bulkCtx("u1", policy, "clerk"), map[string]any{"action": "delete", "scope": "selected", "ids": ids})
	if code != http.StatusAccepted {
		t.Fatalf("status %d: %v, want 202", code, out)
	}
	if len(mb.queued) != 1 || mb.queued[0].Count != n {
		t.Fatalf("queued = %+v, want one job of %d", mb.queued, n)
	}
	if err := x.ui.RunBulkJob(context.Background(), mb.queued[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := invoiceIDs(t, x); !slices.Equal(got, []string{"inv-1"}) {
		t.Fatalf("%d rows left, want inv-1 alone", len(got))
	}
}

// A page of more rows than one in-list holds still names each row's
// related record, whether the rows share one record or name many.
func TestRelationLabelsPastTheInListCap(t *testing.T) {
	const n = filter.MaxINListEntries + 5
	for _, tc := range []struct {
		name string
		user func(i int) int
	}{
		{"many records", func(i int) int { return i }},
		{"one record", func(int) int { return 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			public := &entity.ExposureConfig{Public: true}
			ents := map[string]entity.EntityConfig{
				"users": {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: public},
				"posts": {
					Fields: fields(
						schema.Field{Name: "title", Type: schema.String},
						schema.Field{Name: "author_id", Type: schema.Relation, To: "users"},
					),
					Exposure: public,
				},
			}
			rows := map[string][]map[string]any{}
			for i := range n {
				rows["users"] = append(rows["users"], map[string]any{"id": fmt.Sprintf("usr-%d", i), "name": fmt.Sprintf("Author %d.", i)})
				rows["posts"] = append(rows["posts"], map[string]any{"id": fmt.Sprintf("p%d", i), "title": "Post", "author_id": fmt.Sprintf("usr-%d", tc.user(i))})
			}
			x := newTestUI(t, ents, rows)
			body := listHTML(t, x.ui.List("posts").PageSize(2*n), x.userCtx("/posts", "", "u1"))
			for _, i := range []int{0, n - 1} {
				if want := fmt.Sprintf("Author %d.", tc.user(i)); !strings.Contains(body, want) {
					t.Errorf("the page of %d rows does not name %q", n, want)
				}
			}
		})
	}
}
