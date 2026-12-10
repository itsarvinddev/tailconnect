import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import { initLocale } from './lib/i18n';
import { initTheme } from './lib/theme';
import './index.css';

// Resolve theme and locale before first paint so there is zero flash.
initTheme();
initLocale();

const rootEl = document.getElementById('root');
if (!rootEl) {
  throw new Error('Root element #root not found');
}

createRoot(rootEl).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
