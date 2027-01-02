package crud

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"

	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
)

const (
	streamListThreshold = 1000
	streamBufSize       = 32 << 10
	streamFlushRows     = 64
	streamFlushBytes    = 16 << 10
)

var streamBufPool = sync.Pool{
	New: func() any { return bufio.NewWriterSize(nil, streamBufSize) },
}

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
	if flusher, ok := w.(http.Flusher); ok {
		bw := streamBufPool.Get().(*bufio.Writer)
		bw.Reset(w)
		defer func() {
			bw.Reset(nil)
			streamBufPool.Put(bw)
		}()
		batch := &streamBatch{bw: bw, flusher: flusher}
		ch.writeStreamingEnvelope(ctx, batch, batch, rows, cols, total, page, limit)
		return
	}
	ch.writeStreamingEnvelope(ctx, w, nil, rows, cols, total, page, limit)
}

func (ch *CrudHandler) writeStreamingEnvelope(ctx context.Context, dst io.Writer, batch *streamBatch, rows *sql.Rows, cols []string, total, page, limit int) {
	if _, err := io.WriteString(dst, `{"data":[`); err != nil {
		return
	}
	if !ch.streamRowsJSON(ctx, dst, batch, rows, cols) {
		if batch != nil {
			_ = batch.bw.Flush()
		}
		return
	}
	fmt.Fprintf(dst, `],"total":%d,"page":%d,"perPage":%d,"totalPages":%d}`, total, page, limit, pagination.TotalPages(total, limit))
	if batch != nil {
		_ = batch.bw.Flush()
	}
}

func (ch *CrudHandler) streamRowsJSON(ctx context.Context, dst io.Writer, batch *streamBatch, rows *sql.Rows, cols []string) bool {
	enc := json.NewEncoder(dst)
	boolCols := databaseBoolColumnsForEntity(rows, len(cols), ch.snapshotFields(), cols)
	keys := make([]string, len(cols))
	for i, col := range cols {
		keys[i] = ch.convertKey(col)
	}
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	row := make(map[string]any, len(cols))
	for count := 0; rows.Next(); count++ {
		if !ch.scanAndEncodeStreamRow(ctx, dst, enc, rows, keys, boolCols, values, ptrs, row, count > 0) {
			return false
		}
		if batch != nil && !batch.endRow(count == 0) {
			return false
		}
	}
	if err := rows.Err(); err != nil {
		logf("crud: stream rows failed: %v", err)
		return false
	}
	return true
}

type streamBatch struct {
	bw      *bufio.Writer
	flusher http.Flusher
	rows    int
	bytes   int
}

func (b *streamBatch) Write(p []byte) (int, error) {
	n, err := b.bw.Write(p)
	b.bytes += n
	return n, err
}

func (b *streamBatch) endRow(first bool) bool {
	b.rows++
	if !first && b.rows < streamFlushRows && b.bytes < streamFlushBytes {
		return true
	}
	if err := b.bw.Flush(); err != nil {
		return false
	}
	b.flusher.Flush()
	b.rows, b.bytes = 0, 0
	return true
}

func (ch *CrudHandler) scanAndEncodeStreamRow(ctx context.Context, dst io.Writer, enc *json.Encoder, rows *sql.Rows, keys []string, boolCols []bool, values, ptrs []any, row map[string]any, needComma bool) bool {
	if err := rows.Scan(ptrs...); err != nil {
		logf("crud: stream scan failed: %v", err)
		return false
	}
	clear(row)
	for i, k := range keys {
		row[k] = convertDatabaseValue(values[i], i < len(boolCols) && boolCols[i])
	}
	ch.decodeReadFields(row)
	ch.maskOwn(ctx, row)
	if needComma {
		if _, err := dst.Write(commaBytes); err != nil {
			return false
		}
	}
	return enc.Encode(row) == nil
}

var commaBytes = []byte{','}
