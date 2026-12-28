"use client";

import { useState } from "react";

export function FavoriteButton({
  id,
  initialFavorited,
  small,
}: {
  id: number;
  initialFavorited: boolean;
  small?: boolean;
}) {
  const [favorited, setFavorited] = useState(initialFavorited);
  const [busy, setBusy] = useState(false);

  async function onClick() {
    if (busy) return;
    setBusy(true);
    try {
      const res = await fetch(`/api/items/${id}/favorite`, { method: "POST" });
      if (res.ok) {
        const body = (await res.json()) as { favorited: boolean };
        setFavorited(body.favorited);
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <button
      type="button"
      className={small ? "btn btn--sm" : "btn"}
      data-bench-fav={String(id)}
      aria-pressed={favorited ? "true" : "false"}
      disabled={busy}
      onClick={onClick}
    >
      {favorited ? "Starred" : "Star"}
    </button>
  );
}
