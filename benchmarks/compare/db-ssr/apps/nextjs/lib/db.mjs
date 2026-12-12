import { DatabaseSync } from "node:sqlite";

const DB_PATH = process.env.DB_PATH || "/tmp/fieldnotes-nextjs.db";

const SCHEMA = `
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
`;

function buildArticleMarkdown(id, title, topic, cat) {
  const next = (id % 500) + 1;
  return `## Executive Summary

**${title}** documents how our **${cat}** team tunes *${topic}* on constrained 1 vCPU / 1 GiB nodes. Every measurement below comes from reproducible containerized runs with \`WAL\` enabled and zero background swap.

> Key rule: measure p95 and allocation pressure before adding a cache layer. Most latency spikes come from hidden per-request copies rather than query execution itself.

### Reference Implementation

\`\`\`go
func LoadArticlePage(ctx context.Context, db *sql.DB, id int) (Article, error) {
	const q = "SELECT id, title, body_md FROM articles WHERE id = ?"
	var out Article
	if err := db.QueryRowContext(ctx, q, id).Scan(&out.ID, &out.Title, &out.BodyMD); err != nil {
		return Article{}, fmt.Errorf("load article %d: %w", id, err)
	}
	return out, nil
}
\`\`\`

### Measured Stage Budget (Article #${id})

| Pipeline Stage | Target p50 | Target p95 | Primary Bottleneck |
|---|---:|---:|---|
| Indexed SQLite read | 0.12 ms | 0.45 ms | Page cache hit rate |
| Markdown parse & sanitize | 0.35 ms | 1.10 ms | AST & fence allocation |
| Single-buffer SSR emit | 0.28 ms | 0.90 ms | Subtree string copies |
| Gzip stream + headers | 0.22 ms | 0.70 ms | Dynamic payload size |
| Transactional WAL insert | 0.65 ms | 2.40 ms | Fsync & writer serialization |

### Operational Checklist

- Keep SQLite in \`journal_mode=WAL\` with \`synchronous=NORMAL\` and an explicit \`busy_timeout\` so concurrent readers never stall writers.
- Index every filter and sort pair (\`(category, views DESC)\`) and verify \`EXPLAIN QUERY PLAN\` uses covering indexes.
- Stream HTML top-down into a single buffer instead of copying rendered child strings through every layout wrapper.
- Cross-reference [Article #${next}](/articles/${next}) and the full [database catalog](/articles?category=${cat}) for sibling benchmarks.
`;
}

let dbInstance = null;

function getDB() {
  if (dbInstance) return dbInstance;
  const db = new DatabaseSync(DB_PATH);
  db.exec("PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON; PRAGMA cache_size=-16000;");
  db.exec(SCHEMA);
  const row = db.prepare("SELECT COUNT(*) AS c FROM articles").get();
  if (row.c < 500) {
    const authors = [
      [1, "Elena Vance", "Principal Engineer", "Storage"],
      [2, "Marcus Chen", "Staff Engineer", "Runtime"],
      [3, "Priya Nair", "Distributed Systems Lead", "Replication"],
      [4, "Jonas Lindholm", "Performance Engineer", "Edge"],
      [5, "Sofia Alvarez", "Frontend Architect", "Design Systems"],
      [6, "Devon Brooks", "Reliability Engineer", "Platform"],
    ];
    const cats = ["databases", "architecture", "frontend", "operations"];
    const topics = ["SQLite WAL replication", "streaming HTML buffers", "zero-downtime schema migration", "tail-latency profiling", "edge cache invalidation", "query planner indexing"];
    const statuses = ["published", "published", "published", "updated"];

    db.exec("BEGIN");
    const insAu = db.prepare("INSERT OR IGNORE INTO authors(id, name, role, team) VALUES (?, ?, ?, ?)");
    for (const au of authors) insAu.run(...au);
    const insAr = db.prepare("INSERT OR IGNORE INTO articles(id, slug, title, summary, category, status, reading_min, views, author_id, body_md, published_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)");
    const insCm = db.prepare("INSERT INTO comments(article_id, author_name, body, created_at) VALUES (?, ?, ?, ?)");
    for (let i = 1; i <= 500; i++) {
      const cat = cats[(i - 1) % cats.length];
      const topic = topics[(i - 1) % topics.length];
      const st = statuses[(i - 1) % statuses.length];
      const auID = ((i - 1) % authors.length) + 1;
      const slug = `note-${String(i).padStart(3, "0")}-${cat}`;
      const title = `Field Note #${i}: Production ${topic} Patterns`;
      const summary = `Measured analysis of ${topic} under 1 vCPU / 1 GiB limits, covering replication checkpoints, query plans, and memory stability.`;
      const views = 1000 + ((i * 73) % 9000);
      const readMin = 4 + (i % 9);
      const pub = `2026-${String(((i - 1) % 12) + 1).padStart(2, "0")}-${String(((i - 1) % 28) + 1).padStart(2, "0")}`;
      const body = buildArticleMarkdown(i, title, topic, cat);
      insAr.run(i, slug, title, summary, cat, st, readMin, views, auID, body, pub);
      for (let c = 1; c <= 3; c++) {
        const cname = authors[(auID + c - 1) % authors.length][1];
        const cbody = `Verified benchmark note #${c} on ${topic} — checkpoint latency stayed under ${4 + c * 2} ms.`;
        insCm.run(i, cname, cbody, pub);
      }
    }
    db.exec("COMMIT");
  }
  dbInstance = db;
  return db;
}

export function getHomeData() {
  const db = getDB();
  const counts = db.prepare("SELECT category, COUNT(*) AS count FROM articles GROUP BY category ORDER BY category").all();
  const featured = db.prepare(`
    SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name AS author_name, au.role AS author_role, a.published_at
    FROM articles a JOIN authors au ON au.id = a.author_id
    ORDER BY a.views DESC LIMIT 6`).all();
  const recent = db.prepare(`
    SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name AS author_name, au.role AS author_role, a.published_at
    FROM articles a JOIN authors au ON au.id = a.author_id
    ORDER BY a.id DESC LIMIT 10`).all();
  return { counts, featured, recent };
}

export function searchArticles(search, category, page, pageSize = 20) {
  const db = getDB();
  const clauses = [];
  const args = [];
  if (category && category !== "all") {
    clauses.push("a.category = ?");
    args.push(category);
  }
  const s = (search || "").trim();
  if (s) {
    const like = `%${s}%`;
    clauses.push("(a.title LIKE ? OR a.summary LIKE ?)");
    args.push(like, like);
  }
  const where = clauses.length ? `WHERE ${clauses.join(" AND ")}` : "";
  const total = db.prepare(`SELECT COUNT(*) AS c FROM articles a ${where}`).get(...args).c;
  const totalPages = Math.max(1, Math.ceil(total / pageSize));
  const safePage = Math.min(Math.max(1, page), totalPages);
  const offset = (safePage - 1) * pageSize;
  const items = db.prepare(`
    SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name AS author_name, au.role AS author_role, a.published_at
    FROM articles a JOIN authors au ON au.id = a.author_id ${where}
    ORDER BY a.views DESC LIMIT ? OFFSET ?`).all(...args, pageSize, offset);
  return { items, total, page: safePage, totalPages };
}

export function getArticle(id) {
  const db = getDB();
  const article = db.prepare(`
    SELECT a.id, a.slug, a.title, a.summary, a.category, a.status, a.reading_min, a.views, a.author_id, au.name AS author_name, au.role AS author_role, a.body_md, a.published_at
    FROM articles a JOIN authors au ON au.id = a.author_id
    WHERE a.id = ?`).get(id);
  if (!article) return null;
  const comments = db.prepare("SELECT id, article_id, author_name, body, created_at FROM comments WHERE article_id = ? ORDER BY id DESC LIMIT 20").all(id);
  return { article, comments };
}

export function addComment(articleId, authorName, body) {
  const db = getDB();
  const exists = db.prepare("SELECT 1 FROM articles WHERE id = ?").get(articleId);
  if (!exists) return null;
  const res = db.prepare("INSERT INTO comments(article_id, author_name, body, created_at) VALUES (?, ?, ?, '2026-12-11')").run(articleId, authorName, body);
  return Number(res.lastInsertRowid);
}

export function resetComments() {
  const db = getDB();
  db.exec("DELETE FROM comments WHERE id > 1500");
}
