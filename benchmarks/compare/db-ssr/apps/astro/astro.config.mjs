import { defineConfig } from "astro/config";
import node from "@astrojs/node";

export default defineConfig({
  output: "server",
  adapter: node({ mode: "middleware" }),
  security: { checkOrigin: false },
  vite: {
    ssr: {
      external: ["node:sqlite"],
    },
  },
});
