import { defineConfig, type Plugin } from "vite";
import react from "@vitejs/plugin-react";
import { readdirSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { addDarkRules, hexesIn, svgAttrRules } from "./src/darkcss";

// Dark theme (docs/themes.md): every stylesheet under src/ gets a dark twin after each rule that sets a colour,
// and theme.css gets dark twins for the colours the TSX writes as SVG attributes. Light output is unchanged.
function darkTheme(): Plugin {
  const src = fileURLToPath(new URL("./src/", import.meta.url));
  const tsxHexes = () => readdirSync(src, { recursive: true, encoding: "utf8" })
    .filter((f) => f.endsWith(".tsx"))
    .flatMap((f) => hexesIn(readFileSync(src + f, "utf8")));
  return {
    name: "sanset-dark",
    enforce: "pre",
    transform(code, id) {
      const file = id.split("?")[0];
      if (!file.endsWith(".css") || !file.startsWith(src)) return null;
      if (file.endsWith("/theme.css")) return { code: code + "\n" + svgAttrRules(tsxHexes()) + "\n", map: null };
      return { code: addDarkRules(code), map: null };
    },
  };
}

// Preload the Latin web fonts every page draws with. Without it the browser finds them only after the CSS has
// applied and text is laid out, paints in the fallback font, then swaps and lays out again: text reflows
// (chips on Ask rewrapped, CLS 0.017) and the swap costs a second full layout. Same-origin files, no CDN.
function preloadFonts(): Plugin {
  const want = /^assets\/(inter-latin-(400|500|600|700)|sora-latin-700)-normal-[\w-]+\.woff2$/;
  let base = "/";
  return {
    name: "sanset-preload-fonts",
    configResolved(c) {
      base = c.base;
    },
    transformIndexHtml: {
      order: "post",
      handler(_html, ctx) {
        if (!ctx.bundle) return [];
        return Object.keys(ctx.bundle)
          .filter((f) => want.test(f))
          .sort()
          .map((f) => ({ tag: "link", injectTo: "head" as const, attrs: { rel: "preload", href: base + f, as: "font", type: "font/woff2", crossorigin: "" } }));
      },
    },
  };
}

// Everything is bundled: no CDN, no external fonts (dark site).
export default defineConfig({
  plugins: [react(), preloadFonts(), darkTheme()],
  build: {
    // The site's browsers (air-gapped, not all kept current): Chrome/Edge 109 (last on Windows 7/8/Server 2012)
    // and Firefox ESR 115. Vite's default is Chrome 111 / Firefox 114, which would let newer CSS and JS syntax
    // through untouched. Runtime APIs are not polyfilled: web/test/compat.test.ts checks the built files for them.
    target: ["chrome109", "edge109", "firefox115", "safari16"],
    outDir: "dist",
    emptyOutDir: true,
    assetsInlineLimit: 0,
    sourcemap: false,
    // Pages are lazy routes (main.tsx); libraries get their own long-lived chunks, so a UI
    // change does not invalidate React, and Home does not load the table or chart code.
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: "react", test: /node_modules[\\/](react|react-dom|scheduler|react-router|react-router-dom|cookie|set-cookie-parser)[\\/]/ },
            { name: "query", test: /node_modules[\\/]@tanstack[\\/](query-core|react-query)[\\/]/ },
            { name: "table", test: /node_modules[\\/]@tanstack[\\/](table-core|react-table|virtual-core|react-virtual)[\\/]/ },
            { name: "uplot", test: /node_modules[\\/]uplot[\\/]/ },
          ],
        },
      },
    },
  },
  server: { proxy: { "^/api/": process.env.SANSET_API_PROXY || "http://localhost:8081" } },
});
