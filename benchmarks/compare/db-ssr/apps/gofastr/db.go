package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

type Author struct {
	ID   int
	Name string
	Role string
	Team string
}

type Article struct {
	ID          int
	Slug        string
	Title       string
	Summary     string
	Category    string
	Status      string
	ReadingMin  int
	Views       int
	AuthorID    int
	AuthorName  string
	AuthorRole  string
	BodyMD      string
	PublishedAt string
}

type Comment struct {
	ID         int
	ArticleID  int
	AuthorName string
	Body       string
	CreatedAt  string
}

type CategoryCount struct {
	Category string
	Count    int
}

type ArticleDB struct {
	db      *sql.DB
	writeMu sync.Mutex
}

const seedSQL = `
CREATE TABLE IF NOT EXISTS authors (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	role TEXT NOT NULL,
	team TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS articles (
	id INTEGER PRIMARY KEY,
	slug TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL,
	summary TEXT NOT NULL,
	category TEXT NOT NULL,
	status TEXT NOT NULL,
	reading_min INTEGER NOT NULL,
	views INTEGER NOT NULL,
	author_id INTEGER NOT NULL REFERENCES authors(id),
	body_md TEXT NOT NULL,
	published_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS comments (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	article_id INTEGER NOT NULL REFERENCES articles(id),
	author_name TEXT NOT NULL,
	body TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_articles_cat_views ON articles(category, views DESC);
CREATE INDEX IF NOT EXISTS idx_articles_views ON articles(views DESC);
CREATE INDEX IF NOT EXISTS idx_comments_article ON comments(article_id, id DESC);
`

func OpenArticleDB(path string) (*ArticleDB, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=cache_size(-16000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(16)
	if _, err := db.Exec(seedSQL); err != nil {
		_ = db.Close()
		return nil, err
	}
	adb := &ArticleDB{db: db}
	if err := adb.seedIfEmpty(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return adb, nil
}

func (a *ArticleDB) seedIfEmpty() error {
	var count int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM articles`).Scan(&count); err != nil {
		return err
	}
	if count >= 500 {
		return nil
	}
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := seedAuthorsAndArticles(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func seedAuthorsAndArticles(tx *sql.Tx) error {
	authors := []Author{
		{1, "Elena Vance", "Principal Engineer", "Storage"},
		{2, "Marcus Chen", "Staff Engineer", "Runtime"},
		{3, "Priya Nair", "Distributed Systems Lead", "Replication"},
		{4, "Jonas Lindholm", "Performance Engineer", "Edge"},
		{5, "Sofia Alvarez", "Frontend Architect", "Design Systems"},
		{6, "Devon Brooks", "Reliability Engineer", "Platform"},
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO authors(id, name, role, team) VALUES
		(1, 'Elena Vance', 'Principal Engineer', 'Storage'),
		(2, 'Marcus Chen', 'Staff Engineer', 'Runtime'),
		(3, 'Priya Nair', 'Distributed Systems Lead', 'Replication'),
		(4, 'Jonas Lindholm', 'Performance Engineer', 'Edge'),
		(5, 'Sofia Alvarez', 'Frontend Architect', 'Design Systems'),
		(6, 'Devon Brooks', 'Reliability Engineer', 'Platform')`); err != nil {
		return err
	}
	cats := []string{"databases", "architecture", "frontend", "operations"}
	topics := []string{"SQLite WAL replication", "streaming HTML buffers", "zero-downtime schema migration", "tail-latency profiling", "edge cache invalidation", "query planner indexing"}
	statuses := []string{"published", "published", "published", "updated"}

	artStmt, err := tx.Prepare(`INSERT OR IGNORE INTO articles(id, slug, title, summary, category, status, reading_min, views, author_id, body_md, published_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer artStmt.Close()
	cmtStmt, err := tx.Prepare(`INSERT INTO comments(article_id, author_name, body, created_at) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer cmtStmt.Close()

	for i := 1; i <= 500; i++ {
		cat := cats[(i-1)%len(cats)]
		topic := topics[(i-1)%len(topics)]
		st := statuses[(i-1)%len(statuses)]
		auID := ((i - 1) % len(authors)) + 1
		slug := fmt.Sprintf("note-%03d-%s", i, cat)
		title := fmt.Sprintf("Field Note #%d: Production %s Patterns", i, topic)
		summary := fmt.Sprintf("Measured analysis of %s under 1 vCPU / 1 GiB limits, covering replication checkpoints, query plans, and memory stability.", topic)
		views := 1000 + ((i * 73) % 9000)
		readMin := 4 + (i % 9)
		pub := fmt.Sprintf("2026-%02d-%02d", ((i-1)%12)+1, ((i-1)%28)+1)
		body := buildArticleMarkdown(i, title, topic, cat)
		if _, err := artStmt.Exec(i, slug, title, summary, cat, st, readMin, views, auID, body, pub); err != nil {
			return err
		}
		for c := 1; c <= 3; c++ {
			cname := authors[(auID+c-1)%len(authors)].Name
			cbody := fmt.Sprintf("Verified benchmark note #%d on %s — checkpoint latency stayed under %d ms.", c, topic, 4+c*2)
			if _, err := cmtStmt.Exec(i, cname, cbody, pub); err != nil {
				return err
			}
		}
	}
	return nil
}

func buildArticleMarkdown(id int, title, topic, cat string) string {
	return fmt.Sprintf(`## Executive Summary

**%s** documents how our **%s** team tunes *%s* on constrained 1 vCPU / 1 GiB nodes. Every measurement below comes from reproducible containerized runs with `+"`WAL`"+` enabled and zero background swap.

> Key rule: measure p95 and allocation pressure before adding a cache layer. Most latency spikes come from hidden per-request copies rather than query execution itself.

### Reference Implementation

`+"```go"+`
func LoadArticlePage(ctx context.Context, db *sql.DB, id int) (Article, error) {
	const q = "SELECT id, title, body_md FROM articles WHERE id = ?"
	var out Article
	if err := db.QueryRowContext(ctx, q, id).Scan(&out.ID, &out.Title, &out.BodyMD); err != nil {
		return Article{}, fmt.Errorf("load article %%d: %%w", id, err)
	}
	return out, nil
}
`+"```"+`

### Measured Stage Budget (Article #%d)

| Pipeline Stage | Target p50 | Target p95 | Primary Bottleneck |
|---|---:|---:|---|
| Indexed SQLite read | 0.12 ms | 0.45 ms | Page cache hit rate |
| Markdown parse & sanitize | 0.35 ms | 1.10 ms | AST & fence allocation |
| Single-buffer SSR emit | 0.28 ms | 0.90 ms | Subtree string copies |
| Gzip stream + headers | 0.22 ms | 0.70 ms | Dynamic payload size |
| Transactional WAL insert | 0.65 ms | 2.40 ms | Fsync & writer serialization |

### Operational Checklist

- Keep SQLite in `+"`journal_mode=WAL`"+` with `+"`synchronous=NORMAL`"+` and an explicit `+"`busy_timeout`"+` so concurrent readers never stall writers.
- Index every filter and sort pair (`+"`(category, views DESC)`"+`) and verify `+"`EXPLAIN QUERY PLAN`"+` uses covering indexes.
- Stream HTML top-down into a single buffer instead of copying rendered child strings through every layout wrapper.
- Cross-reference [Article #%d](/articles/%d) and the full [database catalog](/articles?category=%s) for sibling benchmarks.
`, title, cat, topic, id, (id%500)+1, (id%500)+1, cat)
}

func (a *ArticleDB) ResetComments(ctx context.Context) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_, err := a.db.ExecContext(ctx, `DELETE FROM comments WHERE id > 1500`)
	return err
}

func (a *ArticleDB) HomeData(ctx context.Context) ([]CategoryCount, []Article, []Article, error) {
	counts, err := a.categoryCounts(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	featured, err := a.queryArticles(ctx, `
		SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name, au.role, a.published_at
		FROM articles a JOIN authors au ON au.id = a.author_id
		ORDER BY a.views DESC LIMIT 6`)
	if err != nil {
		return nil, nil, nil, err
	}
	recent, err := a.queryArticles(ctx, `
		SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name, au.role, a.published_at
		FROM articles a JOIN authors au ON au.id = a.author_id
		ORDER BY a.id DESC LIMIT 10`)
	if err != nil {
		return nil, nil, nil, err
	}
	return counts, featured, recent, nil
}

func (a *ArticleDB) categoryCounts(ctx context.Context) ([]CategoryCount, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT category, COUNT(*) FROM articles GROUP BY category ORDER BY category`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CategoryCount
	for rows.Next() {
		var cc CategoryCount
		if err := rows.Scan(&cc.Category, &cc.Count); err != nil {
			return nil, err
		}
		out = append(out, cc)
	}
	return out, rows.Err()
}

func (a *ArticleDB) queryArticles(ctx context.Context, query string, args ...any) ([]Article, error) {
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Article
	for rows.Next() {
		var ar Article
		if err := rows.Scan(&ar.ID, &ar.Slug, &ar.Title, &ar.Summary, &ar.Category, &ar.Status, &ar.ReadingMin, &ar.Views, &ar.AuthorID, &ar.AuthorName, &ar.AuthorRole, &ar.PublishedAt); err != nil {
			return nil, err
		}
		out = append(out, ar)
	}
	return out, rows.Err()
}

func (a *ArticleDB) SearchArticles(ctx context.Context, search, category string, page, pageSize int) ([]Article, int, int, error) {
	where, args := buildSearchWhere(search, category)
	var total int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM articles a `+where, args...).Scan(&total); err != nil {
		return nil, 0, 1, err
	}
	totalPages := (total + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
	}
	offset := (page - 1) * pageSize
	qArgs := append(append([]any(nil), args...), pageSize, offset)
	items, err := a.queryArticles(ctx, `
		SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name, au.role, a.published_at
		FROM articles a JOIN authors au ON au.id = a.author_id `+where+`
		ORDER BY a.views DESC LIMIT ? OFFSET ?`, qArgs...)
	return items, total, totalPages, err
}

func buildSearchWhere(search, category string) (string, []any) {
	var clauses []string
	var args []any
	if category != "" && category != "all" {
		clauses = append(clauses, "a.category = ?")
		args = append(args, category)
	}
	if s := strings.TrimSpace(search); s != "" {
		like := "%" + s + "%"
		clauses = append(clauses, "(a.title LIKE ? OR a.summary LIKE ?)")
		args = append(args, like, like)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(clauses, " AND "), args
}

func (a *ArticleDB) GetArticle(ctx context.Context, id int) (Article, []Comment, bool, error) {
	var ar Article
	err := a.db.QueryRowContext(ctx, `
		SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name, au.role, a.body_md, a.published_at
		FROM articles a JOIN authors au ON au.id = a.author_id
		WHERE a.id = ?`, id).Scan(
		&ar.ID, &ar.Slug, &ar.Title, &ar.Summary, &ar.Category, &ar.Status,
		&ar.ReadingMin, &ar.Views, &ar.AuthorID, &ar.AuthorName, &ar.AuthorRole, &ar.BodyMD, &ar.PublishedAt,
	)
	if err == sql.ErrNoRows {
		return Article{}, nil, false, nil
	}
	if err != nil {
		return Article{}, nil, false, err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id, article_id, author_name, body, created_at FROM comments WHERE article_id = ? ORDER BY id DESC LIMIT 20`, id)
	if err != nil {
		return ar, nil, true, err
	}
	defer rows.Close()
	var comments []Comment
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.ID, &c.ArticleID, &c.AuthorName, &c.Body, &c.CreatedAt); err != nil {
			return ar, nil, true, err
		}
		comments = append(comments, c)
	}
	return ar, comments, true, rows.Err()
}

var ErrArticleNotFound = errors.New("article not found")

func (a *ArticleDB) AddComment(ctx context.Context, articleID int, authorName, body string) (int64, error) {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	var exists int
	if err := a.db.QueryRowContext(ctx, `SELECT 1 FROM articles WHERE id = ?`, articleID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrArticleNotFound
		}
		return 0, err
	}
	res, err := a.db.ExecContext(ctx, `INSERT INTO comments(article_id, author_name, body, created_at) VALUES (?, ?, ?, '2026-12-11')`, articleID, authorName, body)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}
