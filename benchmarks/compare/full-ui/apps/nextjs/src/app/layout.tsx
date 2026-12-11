import type { Metadata } from "next";
import Link from "next/link";
import { Toaster } from "sonner";
import { Breadcrumbs } from "@/components/Breadcrumbs";
import { ShellControls } from "@/components/ShellControls";
import { getPaletteCommands } from "@/lib/store";
import "./globals.css";

export const metadata: Metadata = {
  title: "PulseBench",
  description: "PulseBench full-UI comparative benchmark on Next.js App Router.",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  const commands = getPaletteCommands();
  return (
    <html lang="en" suppressHydrationWarning>
      <head>
        <script
          dangerouslySetInnerHTML={{
            __html: `(function(){try{var t=localStorage.getItem("pulse-theme");if(t==="dark"){document.documentElement.classList.add("dark");document.documentElement.setAttribute("data-theme","dark");}}catch(e){}})();`,
          }}
        />
      </head>
      <body className="min-h-screen bg-white text-slate-900 dark:bg-slate-950 dark:text-slate-100 antialiased">
        <div data-bench-shell="main">
          <header
            className="border-b border-slate-200 dark:border-slate-800 bg-white/90 dark:bg-slate-950/90 backdrop-blur"
            data-bench-header="1"
          >
            <div className="mx-auto max-w-5xl px-5 py-3 flex items-center justify-between gap-4">
              <div className="flex items-center gap-6">
                <Link className="font-bold tracking-tight text-slate-900 dark:text-white" href="/">
                  PulseBench
                </Link>
                <nav
                  className="flex items-center gap-4 text-sm font-medium text-slate-600 dark:text-slate-300"
                  aria-label="Primary"
                  data-bench-nav="1"
                >
                  <Link className="hover:text-slate-900 dark:hover:text-white" href="/">
                    Overview
                  </Link>
                  <Link className="hover:text-slate-900 dark:hover:text-white" href="/catalog">
                    Catalog
                  </Link>
                  <Link className="hover:text-slate-900 dark:hover:text-white" href="/items/1">
                    Featured Item
                  </Link>
                  <Link className="hover:text-slate-900 dark:hover:text-white" href="/settings">
                    Settings
                  </Link>
                </nav>
              </div>
              <ShellControls commands={commands} />
            </div>
          </header>
          <div className="mx-auto max-w-5xl px-5 py-4">
            <Breadcrumbs />
            <main id="main-content" className="mt-4">
              {children}
            </main>
          </div>
          <Toaster position="bottom-right" />
        </div>
      </body>
    </html>
  );
}
