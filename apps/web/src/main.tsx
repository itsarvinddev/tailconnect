import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import { initLocale } from './lib/i18n';
import './index.css';

// Resolve the stored/browser locale before the first paint so every `t()` call
// (including ones outside React components) sees the right table.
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
