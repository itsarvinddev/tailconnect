import { fileURLToPath } from 'node:url';
import react from '@vitejs/plugin-react';
import { defineConfig, loadEnv, type ViteDevServer } from 'vite';
import { versionPattern } from './src/downloads';

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, process.cwd(), 'TAILASSIST_');
  const version = env.TAILASSIST_DOWNLOAD_VERSION ?? '';
  if (version && !versionPattern.test(version))
    throw new Error('Invalid TAILASSIST_DOWNLOAD_VERSION');
  return {
    define: {
      'import.meta.env.TAILASSIST_DOWNLOAD_VERSION': JSON.stringify(version),
      'import.meta.env.TAILASSIST_SIGNED_CHECKSUMS': JSON.stringify(
        env.TAILASSIST_SIGNED_CHECKSUMS === 'true',
      ),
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
