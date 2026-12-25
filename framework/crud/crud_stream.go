package crud

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
)

// streamListThreshold is the limit at which List streams its rows.
const streamListThreshold = 1000

// ServeStreamingList writes the list envelope List answers, encoding the
// rows one at a time instead of buffering them. It applies List's scope,
// query and offset checks, and refuses an entity with AfterList hooks.
// An explicit ?offset= overrides the offset implied by page and limit.
func (ch *CrudHandler) ServeStreamingList(ctx context.Context, w http.ResponseWriter, r *http.Request, cols []string, filters []filter.ParsedFilter, nested []nestedFilter, sorts []filter.ParsedSort, page, limit int, extraWhere []hook.WhereClause) {
	w.Header().Set("Cache-Control", "no-store")
	if !ch.requireScope(w, r, opRead) {
		return
	}
	if ch.Hooks != nil && len(ch.Hooks.HooksFor(hook.AfterList)) > 0 {
		writeJSONError(w, r, http.StatusBadRequest, reasonStreamAfterList)
		return
	}
	q, err := ch.readQuery(r)
	if err != nil {
		writeBadQuery(w, r, err)
		return
	}
	if !ch.requireBoundedOffset(w, r, q.Get("offset"), strconv.Itoa(page), limit) {
		return
	}
	ch.serveStreamingList(ctx, w, r, q, cols, filters, nested, sorts, page, limit, extraWhere)
}

func (ch *CrudHandler) serveStreamingList(ctx context.Context, w http.ResponseWriter, r *http.Request, q url.Values, cols []string, filters []filter.ParsedFilter, nested []nestedFilter, sorts []filter.ParsedSort, page, limit int, extraWhere []hook.WhereClause) {
	total, err := ch.countListRows(ctx, r, q, filters, nested, extraWhere)
	if err != nil {
		writeInternalError(w, r, "crud: stream count failed: %v", err)
		return
	}
	qb, offset, page := ch.buildListSelect(ctx, r, q, cols, filters, nested, sorts, page, limit, extraWhere)
	if offset > 0 {
		qb.Offset(offset)
	}
	dataSQL, dataArgs := qb.Build()
	rows, err := ch.conn(ctx).QueryContext(ctx, dataSQL, dataArgs...)
	if err != nil {
		writeInternalError(w, r, "crud: stream query failed: %v", err)
		return
	}
	defer rows.Close()

	w.Header().Set("Content-Type", "application/json")
	if _, err := fmt.Fprintf(w, `{"data":[`); err != nil {
		return
	}
	if !ch.streamRowsJSON(ctx, w, rows, cols) {
		return
	}
	fmt.Fprintf(w, `],"total":%d,"page":%d,"perPage":%d,"totalPages":%d}`, total, page, limit, pagination.TotalPages(total, limit))
}

func (ch *CrudHandler) streamRowsJSON(ctx context.Context, w http.ResponseWriter, rows *sql.Rows, cols []string) bool {
	flusher, _ := w.(http.Flusher)
	enc := json.NewEncoder(w)
	boolCols := databaseBoolColumnsForEntity(rows, len(cols), ch.snapshotFields(), cols)
	for first := true; rows.Next(); first = false {
		row, err := scanRowWithBoolColumns(rows, cols, ch.convertKey, boolCols)
		if err != nil {
			logf("crud: stream scan failed: %v", err)
			return false
		}
		ch.decodeReadFields(row)
		ch.maskOwn(ctx, row)
		if !first {
			if _, err := w.Write([]byte(",")); err != nil {
				return false
			}
		}
		if err := enc.Encode(row); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
	if err := rows.Err(); err != nil {
		logf("crud: stream rows failed: %v", err)
		return false
	}
	return true
}
