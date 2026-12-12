import type { APIRoute } from "astro";
import { addComment } from "../../../../lib/db.mjs";

export const POST: APIRoute = async ({ params, request }) => {
  const id = Number.parseInt(params.id || "0", 10);
  if (!id) return new Response("bad id", { status: 400 });
  let payload: any;
  try {
    payload = await request.json();
  } catch {
    return new Response("invalid json", { status: 400 });
  }
  const author = String(payload?.author_name || "").trim();
  const body = String(payload?.body || "").trim();
  if (!author || !body) return new Response("author_name and body required", { status: 400 });
  const cid = addComment(id, author, body);
  return new Response(JSON.stringify({ id: cid, article_id: id, author_name: author }), {
    status: 201,
    headers: { "Content-Type": "application/json" },
  });
};
