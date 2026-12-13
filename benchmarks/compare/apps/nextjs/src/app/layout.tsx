import type { Metadata } from "next";
import Link from "next/link";
import { Breadcrumbs } from "@/components/Breadcrumbs";
import "./globals.css";

export const metadata: Metadata = {
  title: "PulseBench",
  description: "PulseBench comparative UI benchmark on Next.js App Router.",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en">
      <body>
        <div data-bench-shell="main">
          <header className="site-header" data-bench-header="1">
            <div className="container header-row">
              <Link className="brand" href="/">
                PulseBench
              </Link>
              <nav className="nav" aria-label="Primary" data-bench-nav="1">
                <Link href="/">Overview</Link>
                <Link href="/catalog">Catalog</Link>
                <Link href="/items/1">Featured Item</Link>
                <Link href="/settings">Settings</Link>
              </nav>
            </div>
          </header>
          <div className="container">
            <Breadcrumbs />
            <main id="main-content">{children}</main>
          </div>
        </div>
      </body>
    </html>
  );
}
