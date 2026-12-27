import { fileURLToPath } from 'node:url';
import react from '@vitejs/plugin-react';
import { defineConfig, type ViteDevServer } from 'vite';
import { siteEnv } from './buildEnv';
import { versionPattern } from './src/downloads';

export default defineConfig(({ mode }) => {
  const env = siteEnv(mode);
  const version = env.downloadVersion;
  if (version && !versionPattern.test(version))
    throw new Error('Invalid TAILCONNECT_DOWNLOAD_VERSION');
  return {
    define: {
      'import.meta.env.TAILCONNECT_DOWNLOAD_VERSION': JSON.stringify(version),
      'import.meta.env.TAILCONNECT_SIGNED_CHECKSUMS': JSON.stringify(env.signedChecksums),
      'import.meta.env.VITE_TAILCONNECT_URL': JSON.stringify(env.releaseUrl),
      'import.meta.env.VITE_TAILCONNECT_SOURCE_URL': JSON.stringify(env.sourceUrl),
    },
    plugins: [
      react(),
      {
        name: 'local-docs',
        configureServer(server: ViteDevServer) {
          server.middlewares.use((request, response, next) => {
            if (!/^\/docs(?:[/?]|$)/.test(request.url ?? '')) return next();
            response.writeHead(302, { Location: `http://127.0.0.1:3001${request.url}` });
            response.end();
          });
        },
      },
    ],
    build: {
      rollupOptions: {
        input: {
          main: fileURLToPath(new URL('index.html', import.meta.url)),
          stats: fileURLToPath(new URL('stats.html', import.meta.url)),
        },
      },
    },
    server: { host: '127.0.0.1', port: 5174 },
  };
});
