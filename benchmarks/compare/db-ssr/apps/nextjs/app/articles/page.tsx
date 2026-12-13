import { searchArticles } from "../../lib/db.mjs";
import { firstQueryParam } from "../../lib/validation.mjs";

export const dynamic = "force-dynamic";

export default async function ArticlesPage({ searchParams }: { searchParams: Promise<Record<string, string | string[] | undefined>> }) {
  const sp = await searchParams;
  const q = firstQueryParam(sp.q).trim();
  const category = firstQueryParam(sp.category).trim();
  const pageNum = Math.max(1, Number.parseInt(firstQueryParam(sp.page) || "1", 10) || 1);
  const { items, total, page, totalPages } = searchArticles(q, category, pageNum, 20);
  return (
    <>
      <h1>Engineering Field Notes</h1>
      <form method="GET" action="/articles" className="card">
        <input name="q" defaultValue={q} placeholder="Search title or summary" />
        <select name="category" defaultValue={category}>
          <option value="">All categories</option>
          <option value="databases">Databases</option>
          <option value="architecture">Architecture</option>
          <option value="frontend">Frontend</option>
          <option value="operations">Operations</option>
        </select>
        <button type="submit">Search</button>
      </form>
      <p>{total} matching articles (page {page} of {totalPages})</p>
      <table>
        <thead><tr><th>Article</th><th>Category</th><th>Author</th><th>Status</th><th>Views</th><th>Read</th></tr></thead>
        <tbody>
          {items.map((ar: any) => (
            <tr key={ar.id}>
              <td><a href={`/articles/${ar.id}`}>{ar.title}</a></td>
              <td>{ar.category}</td>
              <td>{ar.author_name}</td>
              <td><span className="badge">{ar.status}</span></td>
              <td>{ar.views}</td>
              <td>{ar.reading_min} min</td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}
