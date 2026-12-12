import { NextResponse } from "next/server";
import { toggleFavorite } from "@/lib/store";
import { parsePositiveIntId } from "@/lib/validation";

export async function POST(
  _req: Request,
  context: { params: Promise<{ id: string }> }
) {
  const { id } = await context.params;
  const numId = parsePositiveIntId(id);
  if (numId === null) {
    return NextResponse.json({ error: "invalid id" }, { status: 400 });
  }
  const it = toggleFavorite(numId);
  if (!it) {
    return NextResponse.json({ error: "not found" }, { status: 404 });
  }
  return NextResponse.json({ id: it.id, favorited: it.favorited });
}
