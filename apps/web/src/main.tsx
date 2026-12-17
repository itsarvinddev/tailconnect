import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import { initLocale, localeReady } from './lib/i18n';
import { initShell } from './lib/shell';
import { initTheme } from './lib/theme';
import '@fontsource-variable/inter/wght.css';
import '@fontsource-variable/montserrat/wght.css';
import './index.css';

initTheme();
initLocale();
initShell();

const rootEl = document.getElementById('root');
if (!rootEl) {
  throw new Error('Root element #root not found');
}

const root = createRoot(rootEl);
void localeReady().then(() => {
  root.render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
});
