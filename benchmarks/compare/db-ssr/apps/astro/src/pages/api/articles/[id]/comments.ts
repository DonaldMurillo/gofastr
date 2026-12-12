import type { APIRoute } from "astro";
import { addComment } from "../../../../lib/db.mjs";
import { parsePositiveIntId } from "../../../../lib/validation.mjs";

export const POST: APIRoute = async ({ params, request }) => {
  const id = parsePositiveIntId(params.id);
  if (id === null) return new Response("bad id", { status: 400 });
  let payload: unknown;
  try {
    payload = await request.json();
  } catch {
    return new Response("invalid json", { status: 400 });
  }
  if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
    return new Response("invalid json", { status: 400 });
  }
  const obj = payload as Record<string, unknown>;
  const author = typeof obj.author_name === "string" ? obj.author_name.trim() : "";
  const body = typeof obj.body === "string" ? obj.body.trim() : "";
  if (!author || !body) return new Response("author_name and body required", { status: 400 });
  let cid: number | null;
  try {
    cid = addComment(id, author, body);
  } catch (err) {
    console.error("add comment failed:", err);
    return new Response("write failed", { status: 500 });
  }
  if (cid === null) return new Response("article not found", { status: 404 });
  return new Response(JSON.stringify({ id: cid, article_id: id, author_name: author }), {
    status: 201,
    headers: { "Content-Type": "application/json" },
  });
};
