import { NextResponse } from "next/server";
import { addComment } from "../../../../../lib/db.mjs";

export const dynamic = "force-dynamic";

export async function POST(req: Request, ctx: { params: Promise<{ id: string }> }) {
  const { id } = await ctx.params;
  const numId = Number.parseInt(id, 10);
  if (!numId) return new NextResponse("bad id", { status: 400 });
  let payload: any;
  try {
    payload = await req.json();
  } catch {
    return new NextResponse("invalid json", { status: 400 });
  }
  const author = String(payload?.author_name || "").trim();
  const body = String(payload?.body || "").trim();
  if (!author || !body) return new NextResponse("author_name and body required", { status: 400 });
  const cid = addComment(numId, author, body);
  return NextResponse.json({ id: cid, article_id: numId, author_name: author }, { status: 201 });
}
