import type { ReactNode } from "react";

export const metadata = {
  title: "FieldNotes",
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <head>
        <style>{`
          body{font-family:system-ui,sans-serif;margin:0;color:#0f172a;background:#f8fafc}
          .wrap{max-width:1080px;margin:0 auto;padding:1.5rem}
          header{background:#fff;border-bottom:1px solid #e2e8f0;padding:1rem 0}
          nav a{margin-right:1rem;color:#0f172a;text-decoration:none;font-weight:600}
          .grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:1rem}
          .card{background:#fff;border:1px solid #e2e8f0;border-radius:10px;padding:1rem}
          .stats{display:grid;grid-template-columns:repeat(4,1fr);gap:.75rem;margin:1rem 0}
          table{width:100%;border-collapse:collapse;background:#fff;border:1px solid #e2e8f0}
          th,td{padding:.65rem .8rem;border-bottom:1px solid #e2e8f0;text-align:left}
          .badge{display:inline-block;padding:.15rem .5rem;border-radius:999px;background:#e0f2fe;font-size:.8rem}
          .prose pre{background:#0f172a;color:#e2e8f0;padding:1rem;border-radius:8px;overflow:auto}
        `}</style>
      </head>
      <body>
        <header>
          <div className="wrap">
            <nav>
              <a href="/">FieldNotes</a>
              <a href="/articles">Articles</a>
              <a href="/articles/42">Featured Note</a>
            </nav>
          </div>
        </header>
        <main className="wrap">{children}</main>
      </body>
    </html>
  );
}
