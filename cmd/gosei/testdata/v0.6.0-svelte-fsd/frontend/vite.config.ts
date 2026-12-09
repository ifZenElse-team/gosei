import { svelte } from '@sveltejs/vite-plugin-svelte'
import { fileURLToPath } from 'node:url'
import { defineConfig, loadEnv } from 'vite'

// https://vite.dev/config/
export default defineConfig(({ mode }) => {
  // The backend reads its port from ../.env; so does the dev server, to
  // know where to send API requests.
  const env = loadEnv(mode, '..', 'WEB__')
  const backend = `http://127.0.0.1:${env.WEB__PORT || '8080'}`

  return {
    plugins: [svelte()],
    resolve: {
      // @/ is src/: a module imports from another layer by its public API,
      // '@/shared/api', and from its own slice by a relative path.
      alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
    },
    server: {
      // In development the frontend and the API have different ports. The
      // dev server forwards API requests to the backend, so the browser
      // sees one origin — as it does in production, where the backend
      // serves the built frontend itself.
      proxy: {
        '/v1': backend,
        '/healthz': backend,
        '/readyz': backend,
        '/docs': backend,
        '/openapi.json': backend,
        '/openapi.yaml': backend,
        '/schemas': backend,
      },
    },
    build: {
      // The build goes where the Go binary embeds it from.
      outDir: '../internal/frontend/dist',
      emptyOutDir: true,
    },
  }
})
