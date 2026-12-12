import { marked } from "marked";
import { notFound } from "next/navigation";
import { getArticle } from "../../../lib/db.mjs";
import { parsePositiveIntId } from "../../../lib/validation.mjs";

export const dynamic = "force-dynamic";

export default async function ArticleDetailPage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  const numId = parsePositiveIntId(id);
  const data = numId !== null ? getArticle(numId) : null;
  if (!data) notFound();
  const { article, comments } = data;
  const bodyHtml = marked.parse(article.body_md, { gfm: true }) as string;
  return (
    <>
      <article className="card">
        <h1>{article.title}</h1>
        <p>{article.author_name} ({article.author_role}) · {article.published_at} · {article.reading_min} min read · <span className="badge">{article.category}</span> · {article.views} views</p>
        <div className="prose" dangerouslySetInnerHTML={{ __html: bodyHtml }} />
      </article>
      <section className="card" style={{ marginTop: "1rem" }}>
        <h2>Discussion ({comments.length})</h2>
        {comments.map((c: any) => (
          <div key={c.id} style={{ borderTop: "1px solid #e2e8f0", padding: "0.75rem 0" }}>
            <strong>{c.author_name}</strong> <small>{c.created_at}</small>
            <p>{c.body}</p>
          </div>
        ))}
      </section>
    </>
  );
}
