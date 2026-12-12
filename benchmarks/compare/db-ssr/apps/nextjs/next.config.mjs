/** @type {import('next').NextConfig} */
const nextConfig = {
  output: "standalone",
  compress: true,
  serverExternalPackages: ["node:sqlite"],
  async rewrites() {
    return [
      { source: "/__bench/stats", destination: "/api/bench/stats" },
      { source: "/__bench/reset", destination: "/api/bench/reset" },
    ];
  },
};

export default nextConfig;
