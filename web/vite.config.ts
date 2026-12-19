/// <reference types="vitest/config" />
import { defineConfig, type Plugin } from 'vite';
import { randomBytes } from 'node:crypto';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import tailwindcss from '@tailwindcss/vite';
import { writeFileSync } from 'node:fs';
import { resolve } from 'node:path';

// Vite empties dist/ on every build; recreate the committed placeholder so
// `go build` (which embeds web/dist) keeps working and git stays clean.
function keepGitkeep(): Plugin {
  return {
    name: 'keep-gitkeep',
    apply: 'build',
    closeBundle() {
      writeFileSync(resolve(import.meta.dirname, 'dist/.gitkeep'), '');
    },
  };
}

// KaTeX ships each font as woff2 + woff + ttf. Every browser we target uses
// woff2, so drop the fallbacks (~900 kB) to keep the embedded bundle small.
function katexWoff2Only(): Plugin {
  const fallback = /KaTeX_[\w-]+\.(woff|ttf)$/;
  return {
    name: 'katex-woff2-only',
    apply: 'build',
    generateBundle(_opts, bundle) {
      for (const [name, asset] of Object.entries(bundle)) {
        if (fallback.test(name)) {
          delete bundle[name];
        } else if (asset.type === 'asset' && name.endsWith('.css') && typeof asset.source === 'string') {
          asset.source = asset.source.replace(/,\s*url\([^)]*KaTeX_[^)]*\.(?:woff|ttf)\)\s*format\(["']?(?:woff|truetype)["']?\)/g, '');
        }
      }
    },
  };
}

// Build id: compiled into the bundle (__BUILD_ID__) and written to
// dist/build-id.txt, which the server embeds and reports (/api/models
// "build", SSE message "build"). A tab from an older build then offers a
// reload. 'dev' (dev server, tests) never triggers the banner.
function buildIdFile(id: string): Plugin {
  return {
    name: 'build-id',
    apply: 'build',
    generateBundle() {
      this.emitFile({ type: 'asset', fileName: 'build-id.txt', source: id + '\n' });
    },
  };
}

export default defineConfig(({ command }) => {
  const buildId = command === 'build' ? new Date().toISOString().replace(/\D/g, '').slice(0, 14) + '-' + randomBytes(3).toString('hex') : 'dev';
  return {
    define: { __BUILD_ID__: JSON.stringify(buildId) },
    plugins: [svelte(), tailwindcss(), katexWoff2Only(), buildIdFile(buildId), keepGitkeep()],
    server: {
      port: 5173,
      proxy: {
        '/api': { target: 'http://localhost:8080', changeOrigin: false },
        // OAuth redirect target of the connectors.
        '/connectors/callback': { target: 'http://localhost:8080', changeOrigin: false },
      },
    },
    build: {
      outDir: 'dist',
      emptyOutDir: true,
      target: 'es2022',
      chunkSizeWarningLimit: 400,
      // Never inline assets as data: URIs (Vite would inline small KaTeX fonts,
      // which the CSP's font-src 'self' blocks).
      assetsInlineLimit: 0,
    },
    test: {
      environment: 'jsdom',
      include: ['src/**/*.test.ts'],
      // CI runners are shared and slower than a workstation: the 5s default
      // made component tests (sharesUi, guestUi) fail at random under load.
      testTimeout: process.env.CI ? 30_000 : 5_000,
      hookTimeout: process.env.CI ? 30_000 : 10_000,
    },
    // Tests import .svelte.ts modules; use Svelte's browser build there.
    resolve: process.env.VITEST ? { conditions: ['browser'] } : undefined,
  };
});
