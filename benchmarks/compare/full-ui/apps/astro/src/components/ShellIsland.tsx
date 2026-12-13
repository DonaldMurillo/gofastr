import { useEffect, useState } from "react";
import { navigate } from "astro:transitions/client";
import { Command } from "cmdk";
import { Moon, Search, Sun } from "lucide-react";
import { Toaster } from "sonner";

export interface PaletteItem {
  label: string;
  href: string;
  meta: string;
}

export function ShellIsland({ commands }: { commands: PaletteItem[] }) {
  const [dark, setDark] = useState(false);
  const [open, setOpen] = useState(false);

  useEffect(() => {
    setDark(document.documentElement.classList.contains("dark"));
    function onKeyDown(e: KeyboardEvent) {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setOpen((v) => !v);
      } else if (e.key === "Escape") {
        setOpen(false);
      }
    }
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  function toggleTheme() {
    const next = !dark;
    setDark(next);
    document.documentElement.classList.toggle("dark", next);
    document.documentElement.setAttribute("data-theme", next ? "dark" : "light");
    try {
      localStorage.setItem("pulse-theme", next ? "dark" : "light");
    } catch {
      // ignore
    }
  }

  return (
    <div className="flex items-center gap-2">
      <button
        type="button"
        data-bench-cmd-trigger="1"
        onClick={() => setOpen(true)}
        className="inline-flex items-center gap-2 rounded-md border border-slate-300 dark:border-slate-700 bg-slate-50 dark:bg-slate-900 px-3 py-1.5 text-xs text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800"
      >
        <Search className="h-3.5 w-3.5" />
        <span>Search…</span>
        <kbd className="rounded border border-slate-300 dark:border-slate-700 px-1 text-[10px]">
          Ctrl K
        </kbd>
      </button>
      <button
        type="button"
        data-bench-theme-toggle="1"
        onClick={toggleTheme}
        aria-label={dark ? "Switch to light mode" : "Switch to dark mode"}
        className="inline-flex items-center gap-1 rounded-md border border-slate-300 dark:border-slate-700 px-2.5 py-1.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800"
      >
        {dark ? <Sun className="h-3.5 w-3.5" /> : <Moon className="h-3.5 w-3.5" />}
        <span>{dark ? "Light" : "Dark"}</span>
      </button>

      {open && (
        <div
          className="fixed inset-0 z-50 flex items-start justify-center bg-slate-950/50 pt-20 p-4"
          onClick={(e) => {
            if (e.target === e.currentTarget) setOpen(false);
          }}
        >
          <Command
            role="dialog"
            aria-modal="true"
            aria-label="Command palette"
            data-bench-cmd-panel="1"
            className="w-full max-w-lg rounded-xl border border-slate-200 dark:border-slate-800 bg-white dark:bg-slate-900 shadow-2xl overflow-hidden"
          >
            <div className="border-b border-slate-200 dark:border-slate-800 p-3">
              <Command.Input
                autoFocus
                placeholder="Jump to service or route…"
                data-bench-cmd-input="1"
                className="w-full bg-transparent text-sm text-slate-900 dark:text-white outline-none"
              />
            </div>
            <Command.List className="max-h-72 overflow-y-auto divide-y divide-slate-100 dark:divide-slate-800">
              <Command.Empty className="px-4 py-6 text-center text-sm text-slate-500">
                No matching services.
              </Command.Empty>
              {commands.map((cmd) => (
                <Command.Item
                  key={cmd.href}
                  value={`${cmd.label} ${cmd.meta}`}
                  onSelect={() => {
                    setOpen(false);
                    navigate(cmd.href);
                  }}
                  className="flex items-center justify-between px-4 py-2.5 text-sm cursor-pointer data-[selected=true]:bg-teal-50 dark:data-[selected=true]:bg-teal-950/40"
                >
                  <span className="font-medium">{cmd.label}</span>
                  <span className="text-xs text-slate-500">{cmd.meta}</span>
                </Command.Item>
              ))}
            </Command.List>
          </Command>
        </div>
      )}
      <Toaster position="bottom-right" />
    </div>
  );
}
