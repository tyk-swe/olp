import adapter from '@sveltejs/adapter-static';
import { sveltekit } from '@sveltejs/kit/vite';
import { defineConfig } from 'vitest/config';

const target = process.env.OLP_DEV_API_ORIGIN ?? 'http://127.0.0.1:8082';

export default defineConfig({
  server: {
    proxy: Object.fromEntries(
      [
        '/api/',
        '/v1/',
        '/native/',
        '/code/',
        '/anthropic/',
        '/gemini/',
        '/v1beta/',
        '/bedrock/',
        // A regex, so that `/mcp` and `/mcp?toolset_id=` match while the `/mcp-servers` page does not.
        '^/mcp(?:[/?]|$)',
        '/a2a/',
        '/scim/'
      ].map((prefix) => [prefix, { target, changeOrigin: false, ws: prefix === '/code/' }])
    )
  },
  build: {
    // Keep packaged fonts compatible with the production `font-src 'self'`
    // policy even when a small Unicode subset falls below Vite's inline limit.
    assetsInlineLimit: 0,
    reportCompressedSize: false,
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            { name: 'vendor', test: /node_modules\/.*\/(svelte|@tanstack|openapi-fetch)\//, priority: 20 },
            {
              name: 'core',
              test: /\/src\/lib\/(management|session|format\.ts|platform\.ts|clipboard\.ts)/,
              priority: 15
            },
            {
              name: 'ui',
              test: /\/src\/lib\/(components\/(?!Dialog\.svelte|SecretDialog\.svelte|ConfirmDialog\.svelte|ConfirmAction\.svelte|QueryTable\.svelte|EntityPicker\.svelte|CursorPagination\.svelte|Advanced\.svelte)|shell\/(?!CommandPalette\.svelte))/,
              priority: 10
            }
          ]
        }
      }
    }
  },
  plugins: [sveltekit({ adapter: adapter({ fallback: 'index.html', precompress: true, strict: true }) })],
  test: {
    pool: 'vmThreads',
    testTimeout: 60_000,
    hookTimeout: 60_000,
    allowOnly: false,
    clearMocks: true,
    restoreMocks: true,
    unstubGlobals: true,
    // Persist Vite transforms across runs; the suite re-transforms the same
    // dependency graph on every invocation without it.
    fsModuleCache: true,
    // Local-time conversions are asserted as literal instants, which only means
    // anything if every machine runs the suite in one zone. New York is a zone
    // with a non-zero offset and daylight saving, so a UTC-only assumption
    // cannot hide in a passing test.
    env: { TZ: 'America/New_York' },
    projects: [
      {
        extends: true,
        test: {
          name: 'unit',
          include: ['src/**/*.test.ts'],
          exclude: ['src/**/*.svelte.test.ts'],
          setupFiles: ['tests/unit/support/setup.ts']
        }
      },
      {
        extends: true,
        resolve: { conditions: ['browser'] },
        test: {
          name: 'svelte',
          environment: 'jsdom',
          include: ['src/**/*.svelte.test.ts'],
          setupFiles: ['tests/unit/support/setup.ts', 'tests/unit/support/dialog.ts']
        }
      }
    ]
  }
});
