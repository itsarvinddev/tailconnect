/// <reference types="vite/client" />
import { createRoot, hydrateRoot } from 'react-dom/client';
import { App } from './App';
import { trackPageview } from './beacon';
import './site.css';
import './hero.css';
import './session.css';

const root = document.getElementById('root');
if (root) {
  const site = (
    <App
      releaseUrl={import.meta.env.VITE_TAILCONNECT_URL}
      downloadVersion={import.meta.env.TAILCONNECT_DOWNLOAD_VERSION}
      signedChecksums={import.meta.env.TAILCONNECT_SIGNED_CHECKSUMS}
      sourceUrl={import.meta.env.VITE_TAILCONNECT_SOURCE_URL}
    />
  );
  if (root.hasChildNodes()) hydrateRoot(root, site);
  else createRoot(root).render(site);
}
trackPageview();
