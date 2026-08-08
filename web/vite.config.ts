import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vite'
import { svelte } from '@sveltejs/vite-plugin-svelte'

const goApp = process.env.GO_APP_URL ?? 'http://localhost:8080'

// Keys come from untracked env files at the repo root (export NAME=value) or
// from the same-named environment variable.
function rootEnvKey(file: string, name: string): string {
  if (process.env[name]) return process.env[name]!
  try {
    const envFile = resolve(dirname(fileURLToPath(import.meta.url)), '..', file)
    return readFileSync(envFile, 'utf8').match(new RegExp(`${name}=["']?([^"'\\s]+)`))?.[1] ?? ''
  } catch {
    return ''
  }
}

// Surface the keys via import.meta.env in dev and build.
process.env.VITE_MAPBOX_TOKEN = rootEnvKey('mapbox.env', 'MAPBOX_TOKEN')
process.env.VITE_GOOGLE_MAPS_API_KEY = rootEnvKey('google.env', 'GOOGLE_MAPS_API_KEY')

// https://vite.dev/config/
export default defineConfig({
  plugins: [svelte()],
  server: {
    proxy: {
      '/graphql': goApp,
      '/health': goApp,
    },
  },
})
