"use client";

import { useState } from "react";
import * as Tabs from "@radix-ui/react-tabs";
import * as Collapsible from "@radix-ui/react-collapsible";
import { Check, Copy } from "lucide-react";
import { toast } from "sonner";

export function CopySlugButton({ slug }: { slug: string }) {
  const [copied, setCopied] = useState(false);

  function onCopy() {
    if (navigator.clipboard?.writeText) {
      navigator.clipboard.writeText(slug).catch(() => {});
    }
    setCopied(true);
    toast.success("Copied slug");
  }

  return (
    <button
      type="button"
      data-bench-copy="1"
      data-copied={copied ? "true" : "false"}
      onClick={onCopy}
      className="inline-flex items-center gap-1.5 rounded-md border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium"
    >
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
      <span>{copied ? "Copied" : "Copy slug"}</span>
    </button>
  );
}

export function DetailFavoriteButton({
  id,
  initialFavorited,
}: {
  id: number;
  initialFavorited: boolean;
}) {
  const [favorited, setFavorited] = useState(initialFavorited);
  async function onClick() {
    const res = await fetch(`/api/items/${id}/favorite`, { method: "POST" });
    if (res.ok) {
      const body = (await res.json()) as { favorited: boolean };
      setFavorited(body.favorited);
    }
  }
  return (
    <button
      type="button"
      data-bench-fav={String(id)}
      aria-pressed={favorited ? "true" : "false"}
      onClick={onClick}
      className={
        favorited
          ? "rounded-md border border-teal-700 bg-teal-700 px-3 py-1.5 text-xs font-medium text-white"
          : "rounded-md border border-slate-300 dark:border-slate-700 px-3 py-1.5 text-xs font-medium"
      }
    >
      {favorited ? "Starred" : "Star"}
    </button>
  );
}

export function ItemInteractivePanels({
  overview,
  metrics,
  audit,
  specs,
}: {
  overview: string;
  metrics: string;
  audit: string;
  specs: string;
}) {
  const [open, setOpen] = useState(false);

  return (
    <div className="flex flex-col gap-6">
      <Tabs.Root
        defaultValue="overview"
        data-bench-tabs="1"
        className="rounded-xl border border-slate-200 dark:border-slate-800 overflow-hidden"
      >
        <Tabs.List className="flex border-b border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900">
          <Tabs.Trigger
            value="overview"
            className="px-4 py-2.5 text-sm font-medium border-b-2 border-transparent data-[state=active]:border-teal-700 data-[state=active]:bg-white dark:data-[state=active]:bg-slate-950"
          >
            Overview
          </Tabs.Trigger>
          <Tabs.Trigger
            value="metrics"
            className="px-4 py-2.5 text-sm font-medium border-b-2 border-transparent data-[state=active]:border-teal-700 data-[state=active]:bg-white dark:data-[state=active]:bg-slate-950"
          >
            Metrics
          </Tabs.Trigger>
          <Tabs.Trigger
            value="audit"
            className="px-4 py-2.5 text-sm font-medium border-b-2 border-transparent data-[state=active]:border-teal-700 data-[state=active]:bg-white dark:data-[state=active]:bg-slate-950"
          >
            Audit
          </Tabs.Trigger>
        </Tabs.List>
        <Tabs.Content value="overview" className="p-4 text-sm">
          <p>{overview}</p>
        </Tabs.Content>
        <Tabs.Content value="metrics" className="p-4 text-sm">
          <p>{metrics}</p>
        </Tabs.Content>
        <Tabs.Content value="audit" className="p-4 text-sm">
          <p>{audit}</p>
        </Tabs.Content>
      </Tabs.Root>

      <Collapsible.Root
        open={open}
        onOpenChange={setOpen}
        data-bench-disclosure="1"
        data-open={open ? "true" : "false"}
        className="rounded-xl border border-slate-200 dark:border-slate-800 bg-slate-50 dark:bg-slate-900 p-4"
      >
        <Collapsible.Trigger asChild>
          <button
            type="button"
            data-bench-disclosure-trigger="1"
            className="w-full text-left cursor-pointer font-semibold text-sm"
          >
            Technical specifications
          </button>
        </Collapsible.Trigger>
        <Collapsible.Content className="mt-3 text-sm text-slate-600 dark:text-slate-300">
          <p>{specs}</p>
        </Collapsible.Content>
      </Collapsible.Root>
    </div>
  );
}
