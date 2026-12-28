package search

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"

	"sort"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// PostgresSearch is a full-text search backend backed by a single
// Postgres table whose tsv column is a TSVECTOR maintained via
// to_tsvector at index time.
type PostgresSearch struct {
	db          *sql.DB
	table       string
	quotedTable string
	quotedIndex string
	prefixIndex string
	prefixFn    string
	prefixTrg   string
	language    string

	weightedFields     map[string]byte
	weightedFieldOrder []string
}

// PostgresConfig configures a PostgresSearch.
type PostgresConfig struct {
	// Table is the destination table.
	Table string

	// Language is the tsvector text-search configuration name.
	Language string

	// WeightedFields maps Document.Fields keys (string values only) to a
	// is indexed at that weight; Document.Text is always weight 'A'. A
	// configured field present with a non-string value makes Index
	// return an error.
	WeightedFields map[string]byte
}

var langRe = lazyre.Pattern{Expr: `^[a-z_]+$`}

// NewPostgres constructs a PostgresSearch, validating the table
// identifier (via the same core/query.SafeIdent used across the
// framework), the language allowlist, and every configured weight.
func NewPostgres(db *sql.DB, cfg PostgresConfig) (*PostgresSearch, error) {
	if db == nil {
		return nil, errors.New("search: nil db")
	}
	table := cfg.Table
	if table == "" {
		table = "search_documents"
	}
	safe, err := query.SafeIdent(table)
	if err != nil {
		return nil, fmt.Errorf("search: invalid table name %q: %w", table, err)
	}
	lang := cfg.Language
	if lang == "" {
		lang = "english"
	}
	if !langRe.MatchString(lang) {
		return nil, fmt.Errorf("search: invalid language %q (must match ^[a-z_]+$)", lang)
	}
	wf := make(map[string]byte, len(cfg.WeightedFields))
	for k, w := range cfg.WeightedFields {
		if k == "" {
			return nil, errors.New("search: empty weighted field key")
		}
		if w < 'A' || w > 'D' {
			return nil, fmt.Errorf("search: weight for field %q must be 'A'..'D', got %q", k, w)
		}
		wf[k] = w
	}
	order := make([]string, 0, len(wf))
	for k := range wf {
		order = append(order, k)
	}
	sort.Strings(order)
	registerOwnerEraser(safe)
	return &PostgresSearch{
		db:                 db,
		table:              safe,
		quotedTable:        query.QuoteFolded(safe),
		quotedIndex:        query.QuoteIndexName(pgTsvIndexName(safe)),
		prefixIndex:        query.QuoteIndexName(pgRelName(safe, "_tsv_prefix_idx")),
		prefixFn:           pgName(safe + "_tsv_prefix"),
		prefixTrg:          storedTriggerName(pgName(safe + "_tsv_prefix")),
		language:           lang,
		weightedFields:     wf,
		weightedFieldOrder: order,
	}, nil
}

func splitPGIdent(s string) (schema, base string) {
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		return s[:i], s[i+1:]
	}
	return "", s
}

func joinPGIdent(schema, base string) string {
	if schema == "" {
		return base
	}
	return schema + "." + base
}

func pgName(s string) string {
	schema, base := splitPGIdent(s)
	if len(base) > 63 {
		base = base[:63]
	}
	return joinPGIdent(schema, base)
}

func storedTriggerName(s string) string {
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		s = s[i+1:]
	}
	return strings.ToLower(s)
}

func pgTsvIndexName(s string) string {
	schema, base := splitPGIdent(s)
	name := base + "_tsv_idx"
	if len(name) > 63 {
		name = name[:63]
	}
	if name == base[:min(len(base), 63)] { // the name Postgres stores the table under
		return pgRelName(s, "_tsv_idx")
	}
	return joinPGIdent(schema, name)
}

func pgRelName(s, suffix string) string {
	schema, base := splitPGIdent(s)
	if len(base)+len(suffix) <= 63 {
		return joinPGIdent(schema, base+suffix)
	}
	h := fnv.New32a()
	h.Write([]byte(base))
	tag := fmt.Sprintf("_%08x", h.Sum32())
	prefixLen := 63 - len(tag) - len(suffix)
	if prefixLen < 0 {
		prefixLen = 0
	}
	if prefixLen > len(base) {
		prefixLen = len(base)
	}
	return joinPGIdent(schema, base[:prefixLen]+tag+suffix)
}

// EnsureSchema creates the table and its GIN index if they do not already
// exist.
func (p *PostgresSearch) EnsureSchema(ctx context.Context) error {
	if err := query.RefuseCaseKeptTables(ctx, p.db, p.table); err != nil {
		return fmt.Errorf("search: %w", err)
	}
	//gofastr:allow(GOFASTR1415) a search index is derived from records the entity graph already exports, and a restore re-indexes them; registerOwnerEraser covers erasure by Document.Owner
	createTable := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		id     TEXT PRIMARY KEY NOT NULL,
		type   TEXT NOT NULL,
		text   TEXT NOT NULL,
		fields JSONB,
		tsv    TSVECTOR NOT NULL,
		tsv_prefix TSVECTOR,
		owner  TEXT NOT NULL DEFAULT ''
	)`, p.quotedTable)
	if _, err := p.db.ExecContext(ctx, createTable); err != nil {
		return fmt.Errorf("search: create table: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, fmt.Sprintf(
		`ALTER TABLE %s ADD COLUMN IF NOT EXISTS owner TEXT NOT NULL DEFAULT ''`, p.quotedTable)); err != nil {
		return fmt.Errorf("search: add owner column: %w", err)
	}
	if err := p.ensurePrefixColumn(ctx); err != nil {
		return err
	}
	if err := p.dropLegacyPrefixTrigger(ctx); err != nil {
		return err
	}
	if err := p.adoptLegacyIndexNames(ctx); err != nil {
		return err
	}
	for _, idx := range [][2]string{{p.quotedIndex, "tsv"}, {p.prefixIndex, "tsv_prefix"}} {
		createIndex := fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s USING GIN (%s)`,
			idx[0], p.quotedTable, idx[1])
		if _, err := p.db.ExecContext(ctx, createIndex); err != nil {
			return fmt.Errorf("search: create index: %w", err)
		}
	}
	return nil
}

var afterPrefixBatch func(filled int64)

var prefixBackfillBatch = 1000

// The comment on tsv_prefix says how far a table's vectors are.
// prefixFilledComment is what releases before the hyphen became a word
// boundary left: every row filled, split the old way.
const (
	prefixFilledComment   = "gofastr search: tsv_prefix filled"
	vectorsStaleComment   = "gofastr search: vectors being split again"
	vectorsCurrentComment = "gofastr search: vectors split at hyphens"
)

// gluedPunctuation turns each mark Postgres would keep inside a word into a
// space, as the query's terms are split. The hyphen is one of them: the parser
// reads "INV-1234" as inv and the signed number -1234.
const gluedPunctuation = `'./@+<&~-', '        '`

const prefixTriggerBody = `
BEGIN
	NEW.tsv_prefix := setweight(to_tsvector('simple'::regconfig, translate(NEW.text, ` + gluedPunctuation + `)), 'A');
	FOR i IN 0 .. TG_NARGS - 2 BY 2 LOOP
		NEW.tsv_prefix := NEW.tsv_prefix || setweight(to_tsvector('simple'::regconfig, translate(coalesce(NEW.fields->>TG_ARGV[i], ''), ` + gluedPunctuation + `)), TG_ARGV[i + 1]::"char");
	END LOOP;
	RETURN NEW;
END
`

func (p *PostgresSearch) ensurePrefixColumn(ctx context.Context) error {
	has, comment, err := p.prefixColumn(ctx)
	if err != nil {
		return err
	}
	if !has {
		if _, err := p.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS tsv_prefix TSVECTOR`, p.quotedTable)); err != nil {
			return fmt.Errorf("search: add tsv_prefix: %w", err)
		}
	}
	if err := p.ensurePrefixTrigger(ctx); err != nil {
		return err
	}
	if comment == vectorsCurrentComment {
		return nil
	}
	// A column that was already there may hold vectors an older release
	// split, whatever its comment says: a first fill cut short left none.
	if has {
		if err := p.resplitVectors(ctx); err != nil {
			return err
		}
	}
	if err := p.fillVectors(ctx); err != nil {
		return err
	}
	return p.commentPrefix(ctx, vectorsCurrentComment)
}

func (p *PostgresSearch) prefixColumn(ctx context.Context) (has bool, comment string, err error) {
	var c sql.NullString
	if err := p.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1) AND attname = 'tsv_prefix' AND NOT attisdropped),
		(SELECT col_description(attrelid, attnum) FROM pg_attribute WHERE attrelid = to_regclass($1) AND attname = 'tsv_prefix' AND NOT attisdropped)`,
		p.quotedTable).Scan(&has, &c); err != nil {
		return false, "", fmt.Errorf("search: probe tsv_prefix: %w", err)
	}
	return has, c.String, nil
}

func (p *PostgresSearch) commentPrefix(ctx context.Context, comment string) error {
	if _, err := p.db.ExecContext(ctx, fmt.Sprintf(`COMMENT ON COLUMN %s.tsv_prefix IS '%s'`, p.quotedTable, comment)); err != nil {
		return fmt.Errorf("search: mark tsv_prefix: %w", err)
	}
	return nil
}

// resplitVectors writes tsv and tsv_prefix again for every row an older
// release filled, a batch at a time in id order, and says so on the column
// first. No row is emptied, so each stays as findable as it was until its
// turn comes. It ends when no id is left to pick, not when a batch writes
// nothing, since another session may delete the rows a batch picked. A start
// that is cut short begins again at the first row.
func (p *PostgresSearch) resplitVectors(ctx context.Context) error {
	if err := p.commentPrefix(ctx, vectorsStaleComment); err != nil {
		return err
	}
	tsv, args := p.tsvFromRow()
	args = append(args, "")
	resplit := fmt.Sprintf(`WITH picked AS (
			SELECT id FROM %[1]s WHERE id > $%[3]d AND tsv_prefix IS NOT NULL ORDER BY id LIMIT $1),
		done AS (
			UPDATE %[1]s SET text = text, tsv = %[2]s WHERE id IN (SELECT id FROM picked) RETURNING id)
		SELECT (SELECT count(*) FROM picked), coalesce((SELECT max(id) FROM picked), ''), (SELECT count(*) FROM done)`,
		p.quotedTable, tsv, len(args))
	for {
		args[0] = prefixBackfillBatch
		var picked, written int64
		if err := p.db.QueryRowContext(ctx, resplit, args...).Scan(&picked, &args[len(args)-1], &written); err != nil {
			return fmt.Errorf("search: split the vectors again: %w", err)
		}
		if picked == 0 {
			return nil
		}
		if afterPrefixBatch != nil {
			afterPrefixBatch(written)
		}
	}
}

// tsvFromRow is the SQL that computes a row's tsv as Index splits it today,
// with its arguments: $1 is left for the caller and $2 is the language.
func (p *PostgresSearch) tsvFromRow() (string, []any) {
	args := []any{nil, p.language}
	var tsv strings.Builder
	fmt.Fprintf(&tsv, "setweight(to_tsvector($2::regconfig, translate(text, %s)), 'A')", gluedPunctuation)
	for _, key := range p.weightedFieldOrder {
		args = append(args, key)
		fmt.Fprintf(&tsv, " || setweight(to_tsvector($2::regconfig, translate(coalesce(fields->>$%d, ''), %s)), '%c')",
			len(args), gluedPunctuation, p.weightedFields[key])
	}
	return tsv.String(), args
}

// fillVectors writes tsv again, split as Index splits it today, for every row
// whose tsv_prefix is empty; the trigger fills tsv_prefix on the same write.
func (p *PostgresSearch) fillVectors(ctx context.Context) error {
	tsv, args := p.tsvFromRow()
	backfill := fmt.Sprintf(`UPDATE %[1]s SET text = text, tsv = %[2]s
		WHERE tsv_prefix IS NULL AND id IN (SELECT id FROM %[1]s WHERE tsv_prefix IS NULL LIMIT $1)`,
		p.quotedTable, tsv)
	remaining := fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE tsv_prefix IS NULL)`, p.quotedTable)
	for {
		args[0] = prefixBackfillBatch
		res, err := p.db.ExecContext(ctx, backfill, args...)
		if err != nil {
			return fmt.Errorf("search: backfill tsv_prefix: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("search: backfill tsv_prefix: %w", err)
		}
		if afterPrefixBatch != nil {
			afterPrefixBatch(n)
		}
		if n > 0 {
			continue
		}
		var left bool
		if err := p.db.QueryRowContext(ctx, remaining).Scan(&left); err != nil {
			return fmt.Errorf("search: backfill tsv_prefix: %w", err)
		}
		if !left {
			return nil
		}
	}
}

func (p *PostgresSearch) ensurePrefixTrigger(ctx context.Context) error {
	var trgArgs []string
	var wantArgs []byte
	for _, key := range p.weightedFieldOrder {
		for _, a := range []string{key, string(p.weightedFields[key])} {
			trgArgs = append(trgArgs, a)
			wantArgs = append(append(wantArgs, a...), 0)
		}
	}
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("search: tsv_prefix trigger: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "gofastr search: "+p.quotedTable); err != nil {
		return fmt.Errorf("search: tsv_prefix trigger lock: %w", err)
	}
	fn := query.QuoteFolded(p.prefixFn)
	var src sql.NullString
	var gotArgs []byte
	var hasTrg bool
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT prosrc FROM pg_proc WHERE oid = to_regproc($1)),
		(SELECT tgargs FROM pg_trigger WHERE tgrelid = to_regclass($2) AND tgname = $3),
		EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass($2) AND tgname = $3)`,
		fn, p.quotedTable, p.prefixTrg).Scan(&src, &gotArgs, &hasTrg); err != nil {
		return fmt.Errorf("search: probe tsv_prefix trigger: %w", err)
	}
	if src.String != prefixTriggerBody {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $gofastr$%s$gofastr$`,
			fn, prefixTriggerBody)); err != nil {
			return fmt.Errorf("search: create tsv_prefix function: %w", err)
		}
	}
	if !hasTrg || !bytes.Equal(gotArgs, wantArgs) {
		quoted := make([]string, len(trgArgs))
		for j, a := range trgArgs {
			//gofastr:allow(GOFASTR1502) one quote per configured field key, only when the trigger is (re)created at boot
			if err := tx.QueryRowContext(ctx, `SELECT quote_literal($1)`, a).Scan(&quoted[j]); err != nil {
				return fmt.Errorf("search: quote tsv_prefix trigger argument: %w", err)
			}
		}
		trg := query.QuoteIndexName(p.prefixTrg)
		for _, stmt := range []string{
			fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`, trg, p.quotedTable),
			fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT OR UPDATE OF text, fields ON %s FOR EACH ROW EXECUTE FUNCTION %s(%s)`,
				trg, p.quotedTable, fn, strings.Join(quoted, ", ")),
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("search: create tsv_prefix trigger: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("search: tsv_prefix trigger: %w", err)
	}
	return nil
}

// legacyPgName, legacyPgTsvIndexName and legacyPgRelName name objects the
// way releases before the schema-aware names did: by cutting the whole
// schema.table+suffix string to 63 bytes.
func legacyPgName(s string) string {
	return s[:min(len(s), 63)]
}

func legacyPgTsvIndexName(s string) string {
	name := legacyPgName(s + "_tsv_idx")
	if name == s {
		return legacyPgRelName(s, "_tsv_idx")
	}
	return name
}

func legacyPgRelName(s, suffix string) string {
	if len(s)+len(suffix) <= 63 {
		return s + suffix
	}
	h := fnv.New32a()
	h.Write([]byte(s))
	tag := fmt.Sprintf("_%08x", h.Sum32())
	return s[:min(max(63-len(tag)-len(suffix), 0), len(s))] + tag + suffix
}

// adoptLegacyIndexNames keeps a schema-qualified table's GIN indexes under
// their pre-upgrade names when they exist and the current names do not, so
// an upgrade never builds a second pair beside them.
func (p *PostgresSearch) adoptLegacyIndexNames(ctx context.Context) error {
	schema, _ := splitPGIdent(p.table)
	if schema == "" {
		return nil
	}
	legacyTsv := legacyQuotedIndex(legacyPgTsvIndexName(p.table), p.quotedIndex)
	legacyPrefix := legacyQuotedIndex(legacyPgRelName(p.table, "_tsv_prefix_idx"), p.prefixIndex)
	if legacyTsv == p.quotedIndex && legacyPrefix == p.prefixIndex {
		return nil
	}
	qs := query.QuoteFolded(schema) + "."
	var hasLegacyTsv, hasTsv, hasLegacyPrefix, hasPrefix bool
	if err := p.db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL,
		to_regclass($3) IS NOT NULL, to_regclass($4) IS NOT NULL`,
		qs+legacyTsv, qs+p.quotedIndex, qs+legacyPrefix, qs+p.prefixIndex,
	).Scan(&hasLegacyTsv, &hasTsv, &hasLegacyPrefix, &hasPrefix); err != nil {
		return fmt.Errorf("search: probe index names: %w", err)
	}
	if hasLegacyTsv && !hasTsv {
		p.quotedIndex = legacyTsv
	}
	if hasLegacyPrefix && !hasPrefix {
		p.prefixIndex = legacyPrefix
	}
	return nil
}

// legacyQuotedIndex quotes a pre-upgrade index name as CREATE INDEX spelled
// it, or returns current when the old cut left no name.
func legacyQuotedIndex(legacy, current string) string {
	if _, base := splitPGIdent(legacy); base == "" {
		return current
	}
	return query.QuoteIndexName(legacy)
}

// dropLegacyPrefixTrigger drops the tsv_prefix trigger a release before the
// schema-aware names created under the old cut name, so a row write fires one
// trigger after the upgrade, not two.
func (p *PostgresSearch) dropLegacyPrefixTrigger(ctx context.Context) error {
	legacy := storedTriggerName(legacyPgName(p.table + "_tsv_prefix"))
	if legacy == "" || legacy == p.prefixTrg {
		return nil
	}
	if _, err := p.db.ExecContext(ctx, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`,
		query.QuoteIndexName(legacy), p.quotedTable)); err != nil {
		return fmt.Errorf("search: drop pre-upgrade tsv_prefix trigger: %w", err)
	}
	return nil
}

// Index inserts or replaces a document (UPSERT on id).
func (p *PostgresSearch) Index(ctx context.Context, doc Document) error {
	fieldsJSON, err := marshalFields(doc.Fields)
	if err != nil {
		return err
	}

	args := []any{doc.ID, doc.Type, doc.Text, fieldsJSON, p.language, doc.Owner}
	const textIdx, langIdx = 3, 5

	var tsv strings.Builder
	fmt.Fprintf(&tsv, "setweight(to_tsvector($%d::regconfig, translate($%d, %s)), 'A')", langIdx, textIdx, gluedPunctuation)
	for _, key := range p.weightedFieldOrder {
		v, present := doc.Fields[key]
		if !present {
			continue
		}
		val, ok := v.(string)
		if !ok {
			return fmt.Errorf("search: index %q: weighted field %q must be a string, got %T", doc.ID, key, v)
		}
		args = append(args, val)
		fmt.Fprintf(&tsv, " || setweight(to_tsvector($%d::regconfig, translate($%d, %s)), '%c')",
			langIdx, len(args), gluedPunctuation, p.weightedFields[key])
	}

	stmt := fmt.Sprintf(`INSERT INTO %s AS t (id, type, text, fields, owner, tsv)
VALUES ($1, $2, $3, $4, $6, %s)
ON CONFLICT (id) DO UPDATE SET
	type   = EXCLUDED.type,
	text   = EXCLUDED.text,
	fields = EXCLUDED.fields,
	owner  = EXCLUDED.owner,
	tsv    = EXCLUDED.tsv`,
		p.quotedTable, tsv.String())
	if _, err := p.db.ExecContext(ctx, stmt, args...); err != nil {
		return fmt.Errorf("search: index %q: %w", doc.ID, err)
	}
	return nil
}

// Delete removes a document by ID.
func (p *PostgresSearch) Delete(ctx context.Context, id string) error {
	stmt := fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, p.quotedTable)
	if _, err := p.db.ExecContext(ctx, stmt, id); err != nil {
		return fmt.Errorf("search: delete %q: %w", id, err)
	}
	return nil
}

// Search runs a ranked full-text query.
func (p *PostgresSearch) Search(ctx context.Context, q Query) ([]Result, error) {
	if err := validateFieldEquals(q.FieldEquals); err != nil {
		return nil, err
	}
	var fieldFilter []byte
	if len(q.FieldEquals) > 0 {
		var err error
		fieldFilter, err = json.Marshal(q.FieldEquals)
		if err != nil {
			return nil, fmt.Errorf("search: marshal field filter: %w", err)
		}
	}
	if len(strings.Fields(q.Text)) == 0 {
		return p.searchAll(ctx, q, fieldFilter)
	}
	terms := queryTerms(q.Text)
	if len(terms) == 0 {
		return []Result{}, nil
	}
	rest, last := terms[:len(terms)-1], terms[len(terms)-1]+":*"

	args := []any{tsJoin(rest, last), p.language, last}
	from := "CROSS JOIN to_tsquery($2::regconfig, $1) AS q CROSS JOIN to_tsquery('simple'::regconfig, $3) AS qp"
	var where strings.Builder
	if len(rest) > 0 {
		args = append(args, tsJoin(rest, ""))
		from += fmt.Sprintf(" CROSS JOIN to_tsquery($2::regconfig, $%d) AS qn", len(args))
		where.WriteString("(tsv @@ q OR (tsv_prefix @@ qp AND (numnode(qn) = 0 OR tsv @@ qn)))")
	} else {
		where.WriteString("(tsv @@ q OR tsv_prefix @@ qp)")
	}
	if q.Type != "" {
		args = append(args, q.Type)
		fmt.Fprintf(&where, " AND type = $%d", len(args))
	}
	if len(fieldFilter) > 0 {
		args = append(args, fieldFilter)
		fmt.Fprintf(&where, " AND fields @> $%d::jsonb", len(args))
	}

	offset := max(q.Offset, 0)
	limit := q.Limit

	var paging strings.Builder
	if limit > 0 {
		args = append(args, limit)
		fmt.Fprintf(&paging, " LIMIT $%d", len(args))
	}
	if offset > 0 {
		args = append(args, offset)
		fmt.Fprintf(&paging, " OFFSET $%d", len(args))
	}

	stmt := fmt.Sprintf(`SELECT id, type, text, fields, owner,
	ts_rank(tsv, q) + COALESCE(ts_rank(tsv_prefix, qp), 0) AS score
FROM %s %s
WHERE %s
ORDER BY score DESC, id ASC%s`,
		p.quotedTable, from, where.String(), paging.String())

	rows, err := p.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("search: query: %w", err)
	}
	return scanSearchRows(rows)
}

func (p *PostgresSearch) searchAll(ctx context.Context, q Query, fieldFilter []byte) ([]Result, error) {
	args := []any{}
	var where strings.Builder
	where.WriteString("TRUE")
	if q.Type != "" {
		args = append(args, q.Type)
		fmt.Fprintf(&where, " AND type = $%d", len(args))
	}
	if len(fieldFilter) > 0 {
		args = append(args, fieldFilter)
		fmt.Fprintf(&where, " AND fields @> $%d::jsonb", len(args))
	}

	offset := max(q.Offset, 0)

	var paging strings.Builder
	if q.Limit > 0 {
		args = append(args, q.Limit)
		fmt.Fprintf(&paging, " LIMIT $%d", len(args))
	}
	if offset > 0 {
		args = append(args, offset)
		fmt.Fprintf(&paging, " OFFSET $%d", len(args))
	}

	stmt := fmt.Sprintf(`SELECT id, type, text, fields, owner, 0::float8 AS score
FROM %s
WHERE %s
ORDER BY id ASC%s`,
		p.quotedTable, where.String(), paging.String())

	rows, err := p.db.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, fmt.Errorf("search: query: %w", err)
	}
	return scanSearchRows(rows)
}

func scanSearchRows(rows *sql.Rows) ([]Result, error) {
	defer rows.Close()
	var results []Result
	for rows.Next() {
		var (
			id, docType, text, owner string
			fieldsBytes              []byte
			score                    float64
		)
		if err := rows.Scan(&id, &docType, &text, &fieldsBytes, &owner, &score); err != nil {
			return nil, fmt.Errorf("search: scan: %w", err)
		}
		doc := Document{ID: id, Type: docType, Text: text, Owner: owner}
		if len(fieldsBytes) > 0 {
			var fields map[string]any
			if err := jsonexact.Unmarshal(fieldsBytes, &fields); err != nil {
				return nil, fmt.Errorf("search: unmarshal fields: %w", err)
			}
			doc.Fields = fields
		}
		results = append(results, Result{Document: doc, Score: score})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search: rows: %w", err)
	}
	return results, nil
}

func buildTsQuery(text string) string {
	terms := queryTerms(text)
	if len(terms) == 0 {
		return ""
	}
	return tsJoin(terms[:len(terms)-1], terms[len(terms)-1]+":*")
}

func tsJoin(terms []string, last string) string {
	out := make([]string, 0, len(terms)+1)
	out = append(out, terms...)
	if last != "" {
		out = append(out, last)
	}
	return strings.Join(out, " & ")
}

func queryTerms(text string) []string {
	parts := strings.FieldsFunc(text, func(r rune) bool { return !termRune(r) })
	seen := make(map[string]struct{}, len(parts))
	terms := make([]string, 0, len(parts))
	final := ""
	for _, part := range parts {
		t := sanitizeTsTerm(part)
		if t == "" {
			continue
		}
		final = t
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		terms = append(terms, t)
		if len(terms) >= maxQueryTerms {
			return terms
		}
	}
	if final != "" && final != terms[len(terms)-1] {
		terms = append(terms, final)
	}
	return terms
}

func sanitizeTsTerm(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if termRune(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return strings.Trim(b.String(), "_")
}

func termRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_'
}

var _ Backend = (*PostgresSearch)(nil)
