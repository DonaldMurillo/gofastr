import { NextResponse } from "next/server";
import { addComment } from "../../../../../lib/db.mjs";
import { parsePositiveIntId } from "../../../../../lib/validation.mjs";

export const dynamic = "force-dynamic";

export async function POST(req: Request, ctx: { params: Promise<{ id: string }> }) {
  const { id } = await ctx.params;
  const numId = parsePositiveIntId(id);
  if (numId === null) return new NextResponse("bad id", { status: 400 });
  let payload: unknown;
  try {
    payload = await req.json();
  } catch {
    return new NextResponse("invalid json", { status: 400 });
  }
  if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
    return new NextResponse("invalid json", { status: 400 });
  }
  const obj = payload as Record<string, unknown>;
  const author = typeof obj.author_name === "string" ? obj.author_name.trim() : "";
  const body = typeof obj.body === "string" ? obj.body.trim() : "";
  if (!author || !body) return new NextResponse("author_name and body required", { status: 400 });
  let cid: number | null;
  try {
    cid = addComment(numId, author, body);
  } catch (err) {
    console.error("add comment failed:", err);
    return new NextResponse("write failed", { status: 500 });
  }
  if (cid === null) return new NextResponse("article not found", { status: 404 });
  return NextResponse.json({ id: cid, article_id: numId, author_name: author }, { status: 201 });
}
