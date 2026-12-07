import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// Everything is bundled: no CDN, no external fonts (dark site).
export default defineConfig({
  plugins: [react()],
  build: { outDir: "dist", emptyOutDir: true, assetsInlineLimit: 0, sourcemap: false },
  server: { proxy: { "/api": "http://localhost:8081" } },
});
