/// <reference types="svelte" />
/// <reference types="vite/client" />

interface ImportMetaEnv {
  // Injected from mapbox.env / google.env by vite.config.ts.
  readonly VITE_MAPBOX_TOKEN?: string;
  readonly VITE_GOOGLE_MAPS_API_KEY?: string;
}
