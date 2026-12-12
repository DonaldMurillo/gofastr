import { getHomeData } from "../lib/db.mjs";

export const dynamic = "force-dynamic";

export default function HomePage() {
  const { counts, featured, recent } = getHomeData();
  return (
    <>
      <section className="card">
        <h1>FieldNotes Knowledge Base</h1>
        <p>500 indexed engineering articles queried live from SQLite and rendered server-side under 1 vCPU / 1 GiB.</p>
        <p><a href="/articles">Browse Articles</a> · <a href="/articles/42">Read Note #42</a></p>
      </section>
      <section className="stats">
        {counts.map((c: any) => (
          <div className="card" key={c.category}><div>{c.category}</div><strong>{c.count}</strong></div>
        ))}
      </section>
      <section className="grid">
        {featured.map((ar: any) => (
          <article className="card" key={ar.id}>
            <h3><a href={`/articles/${ar.id}`}>{ar.title}</a></h3>
            <p>{ar.author_name} · {ar.category} · {ar.views} views</p>
            <p>{ar.summary}</p>
          </article>
        ))}
      </section>
      <h2>Latest field notes</h2>
      <table>
        <thead><tr><th>Article</th><th>Category</th><th>Author</th><th>Status</th><th>Views</th><th>Read</th></tr></thead>
        <tbody>
          {recent.map((ar: any) => (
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
