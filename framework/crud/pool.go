package crud

import (
	"database/sql"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/schema"
)

// maxPooledMapEntries is the largest map or slice put back in a pool.
const maxPooledMapEntries = 4096

var rowSlicePool = sync.Pool{
	New: func() any {
		s := make([]map[string]any, 0, 32)
		return &s
	},
}

var rowMapPool = sync.Pool{
	New: func() any {
		m := make(map[string]any, 16)
		return &m
	},
}

var ptrSlicePool = sync.Pool{
	New: func() any {
		s := make([]any, 0, 16)
		return &s
	},
}

func borrowRowSlice() *[]map[string]any {
	return rowSlicePool.Get().(*[]map[string]any)
}

func returnRowSlice(s *[]map[string]any) {
	for i := range *s {
		m := (*s)[i]
		mapLen := len(m)
		for k := range m {
			delete(m, k)
		}
		if mapLen <= maxPooledMapEntries {
			rowMapPool.Put(&m)
		}
		(*s)[i] = nil
	}
	if cap(*s) > maxPooledMapEntries {
		return
	}
	*s = (*s)[:0]
	rowSlicePool.Put(s)
}

func borrowPtrSlice(n int) *[]any {
	s := ptrSlicePool.Get().(*[]any)
	if cap(*s) < n {
		*s = make([]any, n)
	} else {
		*s = (*s)[:n]
	}
	return s
}

func returnPtrSlice(s *[]any) {
	for i := range *s {
		(*s)[i] = nil
	}
	if cap(*s) > maxPooledMapEntries {
		return
	}
	*s = (*s)[:0]
	ptrSlicePool.Put(s)
}

// scanRowsPooled scans rows into pooled maps; the caller returns the result with returnRowSlice.
func scanRowsPooled(rows *sql.Rows, cols []string, keyFunc func(string) string) (*[]map[string]any, error) {
	return scanRowsPooledForEntity(rows, cols, keyFunc, nil)
}

func scanRowsPooledWithKeys(rows *sql.Rows, cols, keys []string) (*[]map[string]any, error) {
	return scanRowsPooledWithKeysForEntity(rows, cols, keys, nil)
}

func scanRowsPooledForEntity(rows *sql.Rows, cols []string, keyFunc func(string) string, fields []schema.Field) (*[]map[string]any, error) {
	return scanRowsPooledWithKeysForEntity(rows, cols, convertedKeys(cols, keyFunc), fields)
}

func scanRowsPooledWithKeysForEntity(rows *sql.Rows, cols, keys []string, fields []schema.Field) (*[]map[string]any, error) {
	results := borrowRowSlice()
	var err error
	*results, err = scanEntityRows(rows, cols, keys, fields, *results, func() map[string]any {
		return *rowMapPool.Get().(*map[string]any)
	})
	if err != nil {
		returnRowSlice(results)
		return nil, err
	}
	return results, nil
}

// scanEntityRows is the one scan loop: each row becomes a map from newRow keyed by keys, bool columns typed.
func scanEntityRows(rows *sql.Rows, cols, keys []string, fields []schema.Field, results []map[string]any, newRow func() map[string]any) ([]map[string]any, error) {
	ncol := len(cols)
	boolCols := databaseBoolColumnsForEntity(rows, ncol, fields, cols)
	ptrs := borrowPtrSlice(ncol)
	valuesPtr := borrowPtrSlice(ncol)
	defer returnPtrSlice(ptrs)
	defer returnPtrSlice(valuesPtr)
	values := *valuesPtr
	for i := range ncol {
		(*ptrs)[i] = &values[i]
	}
	for rows.Next() {
		if err := rows.Scan(*ptrs...); err != nil {
			return results, err
		}
		row := newRow()
		for i := range ncol {
			row[keys[i]] = convertDatabaseValue(values[i], boolCols[i])
		}
		results = append(results, row)
	}
	return results, rows.Err()
}

func convertedKeys(cols []string, keyFunc func(string) string) []string {
	keys := make([]string, len(cols))
	for i, col := range cols {
		keys[i] = keyFunc(col)
	}
	return keys
}
