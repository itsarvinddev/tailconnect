import { resolve } from 'node:path';
import react from '@vitejs/plugin-react';
import { defineConfig, loadEnv, type ViteDevServer } from 'vite';
import { downloadsPlugin, packagesForSite } from './packages';

export default defineConfig(async ({ command, mode }) => {
  const env = loadEnv(mode, process.cwd(), 'TAILASSIST_');
  const packages = await packagesForSite(
    resolve('../../dist'),
    env.TAILASSIST_DOWNLOAD_VERSION,
    command === 'serve',
  );
  return {
    plugins: [
      react(),
      downloadsPlugin(packages),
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
    server: { host: '127.0.0.1', port: 5174 },
  };
});
