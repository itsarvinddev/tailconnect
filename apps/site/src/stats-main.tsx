/// <reference types="vite/client" />
import { createRoot, hydrateRoot } from 'react-dom/client';
import { trackPageview } from './beacon';
import { StatsPage } from './StatsPage';
import './site.css';
import './hero.css';
import './stats.css';

const root = document.getElementById('root');
if (root) {
  const page = (
    <StatsPage
      releaseUrl={import.meta.env.VITE_TAILASSIST_URL}
      downloadVersion={import.meta.env.TAILASSIST_DOWNLOAD_VERSION}
    />
  );
  if (root.hasChildNodes()) hydrateRoot(root, page);
  else createRoot(root).render(page);
}
trackPageview();
