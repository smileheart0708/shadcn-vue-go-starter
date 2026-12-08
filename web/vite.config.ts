import { fileURLToPath } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import vue from '@vitejs/plugin-vue'
import { msw } from 'msw/vite'
import { defineConfig, loadEnv } from 'vite'
import { compression, defineAlgorithm } from 'vite-plugin-compression2'
import vueDevTools from 'vite-plugin-vue-devtools'

const moduleRoot = fileURLToPath(new URL('..', import.meta.url))

export default defineConfig(({ mode }) => {
  // Only `PORT` is needed here for the dev proxy; `VITE_*` is loaded by `envDir`
  // into `import.meta.env`, so a manual `define` would duplicate that source of truth.
  const env = loadEnv(mode, moduleRoot, 'PORT')

  return {
    envDir: moduleRoot,
    plugins: [
      tailwindcss(),
      vueDevTools(),
      vue(),
      // Serves `mockServiceWorker.js` from memory in `vite dev` and emits it at build time
      // only for bundles that import the `virtual:msw` module. Mocking is dev-only (see
      // `main.ts`), so the worker never lands in `dist` or the embedded Go binary.
      msw(),
      compression({
        include: [/\.(css|html|js|json|map|svg|txt|xml)$/],
        algorithms: [defineAlgorithm('gzip', { level: 9 })],
        skipIfLargerOrEqual: true,
      }),
    ],
    // `@` comes from `paths` in tsconfig.app.json: Vite follows the project references declared
    // in tsconfig.json, so the solution file needs no paths of its own. Before this option
    // existed the mapping had to be restated in `resolve.alias`, which made a third copy next to
    // the two tsconfigs. Off by default upstream because it costs a little resolution work per
    // import; for a single alias that is the right trade.
    resolve: { tsconfigPaths: true },
    server: {
      proxy: { '/api': { target: `http://localhost:${env.PORT || '8080'}` } },
    },
    build: { target: 'es2022' },
  }
})
