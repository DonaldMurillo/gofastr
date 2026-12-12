/** @type {import('next').NextConfig} */
const nextConfig = {
  compress: true,
  poweredByHeader: false,
  output: "standalone",
  async rewrites() {
    return [
      { source: "/__bench/:path*", destination: "/api/bench/:path*" },
    ];
  },
};

export default nextConfig;
