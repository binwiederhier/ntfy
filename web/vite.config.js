/* eslint-disable import/no-extraneous-dependencies */
import { createHash } from "node:crypto";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import { VitePWA } from "vite-plugin-pwa";

// The server sends config.js with "Cache-Control: no-cache", but CDNs in front of it are known to
// replace that with their default for .js files (e.g. 4 hours). After an upgrade, the new app would
// then run with the config.js of the old version, which lacks the settings that were added since.
// Giving config.js a different URL in every build makes the cached copy unreachable for the new app.
const configVersion = () => ({
  name: "ntfy-config-version",
  transformIndexHtml: {
    order: "post",
    handler: (html, ctx) => {
      if (!ctx.bundle) {
        return html; // Dev server
      }
      const files = Object.keys(ctx.bundle).sort().join("\n");
      const version = createHash("sha256").update(files).digest("hex").slice(0, 8);
      return html.replace('src="/config.js"', `src="/config.js?v=${version}"`);
    },
  },
});

export default defineConfig(({ mode }) => ({
  build: {
    outDir: "build",
    assetsDir: "static/media",
    sourcemap: true,
  },
  server: {
    port: 3000,
  },
  plugins: [
    react(),
    configVersion(),
    VitePWA({
      registerType: "autoUpdate",
      // see registerSW.js imported by index.jsx
      injectRegister: null,
      strategies: "injectManifest",
      devOptions: {
        enabled: true,
        /* when using generateSW the PWA plugin will switch to classic */
        type: "module",
        navigateFallback: "index.html",
      },
      injectManifest: {
        globPatterns: ["**/*.{js,css,html,ico,png,svg,json}"],
        globIgnores: ["config.js"],
        manifestTransforms: [
          (entries) => ({
            manifest: entries.map((entry) =>
              // this matches the build step in the Makefile.
              // since ntfy needs the ability to serve another page on /index.html,
              // it's renamed and served from server.go as app.html as well.
              entry.url === "index.html"
                ? {
                    ...entry,
                    url: "app.html",
                  }
                : entry,
            ),
          }),
        ],
      },
      // The actual prod manifest is served from the go server, see server.go handleWebManifest.
      manifest: mode === "development" && {
        theme_color: "#317f6f",
        icons: [
          {
            src: "/static/images/pwa-192x192.png",
            sizes: "192x192",
            type: "image/png",
          },
        ],
      },
    }),
  ],
}));
