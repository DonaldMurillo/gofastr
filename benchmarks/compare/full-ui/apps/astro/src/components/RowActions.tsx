import { useState } from "react";
import { navigate } from "astro:transitions/client";
import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { toast } from "sonner";

export function RowActions({
  id,
  name,
  initialFavorited,
}: {
  id: number;
  name: string;
  initialFavorited: boolean;
}) {
  const [favorited, setFavorited] = useState(initialFavorited);
  const [busy, setBusy] = useState(false);

  async function onFavorite() {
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

  async function onArchive() {
    const res = await fetch(`/api/items/${id}/archive`, { method: "POST" });
    if (res.ok) {
      toast.success("Service archived");
      navigate(window.location.pathname + window.location.search);
    }
  }

  return (
    <div className="flex items-center gap-1.5">
      <button
        type="button"
        data-bench-fav={String(id)}
        aria-pressed={favorited ? "true" : "false"}
        disabled={busy}
        onClick={onFavorite}
        className={
          favorited
            ? "inline-flex items-center rounded-md border border-teal-700 bg-teal-700 px-2.5 py-1 text-xs font-medium text-white"
            : "inline-flex items-center rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 px-2.5 py-1 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-50"
        }
      >
        {favorited ? "Starred" : "Star"}
      </button>

      <AlertDialog.Root>
        <AlertDialog.Trigger asChild>
          <button
            type="button"
            data-bench-archive={String(id)}
            className="inline-flex items-center rounded-md bg-red-600 px-2.5 py-1 text-xs font-medium text-white hover:bg-red-700"
          >
            Archive
          </button>
        </AlertDialog.Trigger>
        <AlertDialog.Portal>
          <AlertDialog.Overlay className="fixed inset-0 z-50 bg-slate-950/50" />
          <AlertDialog.Content
            data-bench-confirm-dialog="1"
            className="fixed left-1/2 top-1/2 z-50 w-full max-w-md -translate-x-1/2 -translate-y-1/2 rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 p-6 shadow-2xl"
          >
            <AlertDialog.Title className="text-base font-semibold text-slate-900 dark:text-white">
              Archive {name}?
            </AlertDialog.Title>
            <AlertDialog.Description className="mt-2 text-sm text-slate-600 dark:text-slate-300">
              This removes the service from the active catalog.
            </AlertDialog.Description>
            <div className="mt-5 flex justify-end gap-2">
              <AlertDialog.Cancel asChild>
                <button
                  type="button"
                  className="rounded-md border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-sm font-medium"
                >
                  Cancel
                </button>
              </AlertDialog.Cancel>
              <AlertDialog.Action asChild>
                <button
                  type="button"
                  data-bench-confirm-accept="1"
                  onClick={onArchive}
                  className="rounded-md bg-red-600 px-3 py-1.5 text-sm font-medium text-white hover:bg-red-700"
                >
                  Archive
                </button>
              </AlertDialog.Action>
            </div>
          </AlertDialog.Content>
        </AlertDialog.Portal>
      </AlertDialog.Root>
    </div>
  );
}
