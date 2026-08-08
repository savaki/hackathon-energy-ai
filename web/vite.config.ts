import { defineConfig } from 'vite'
import { svelte } from '@sveltejs/vite-plugin-svelte'

const goApp = process.env.GO_APP_URL ?? 'http://localhost:8080'

// https://vite.dev/config/
export default defineConfig({
  plugins: [svelte()],
  server: {
    proxy: {
      '/graphql': goApp,
      '/health': goApp,
      '/login': goApp,
      '/callback': goApp,
      '/logout': goApp,
    },
  },
})
