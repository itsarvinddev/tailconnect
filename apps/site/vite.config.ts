import { resolve } from 'node:path';
import react from '@vitejs/plugin-react';
import { defineConfig, loadEnv } from 'vite';
import { downloadsPlugin, packagesForSite } from './packages';

export default defineConfig(async ({ command, mode }) => {
  const env = loadEnv(mode, process.cwd(), 'TAILASSIST_');
  const packages = await packagesForSite(
    resolve('../../dist'),
    env.TAILASSIST_DOWNLOAD_VERSION,
    command === 'serve',
  );
  return {
    plugins: [react(), downloadsPlugin(packages)],
    server: { host: '127.0.0.1', port: 5174 },
  };
});
