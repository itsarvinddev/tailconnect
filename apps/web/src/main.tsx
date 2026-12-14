import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import { initLocale, localeReady } from './lib/i18n';
import { initShell } from './lib/shell';
import { initTheme } from './lib/theme';
import '@fontsource-variable/inter/wght.css';
import '@fontsource-variable/montserrat/wght.css';
import './index.css';

// Resolve theme and locale before first paint so there is zero flash.
initTheme();
initLocale();
// Inside the desktop app's own window, behave like an app rather than a page.
initShell();

const rootEl = document.getElementById('root');
if (!rootEl) {
  throw new Error('Root element #root not found');
}

const root = createRoot(rootEl);
// Only the language in use is downloaded. Wait for it (briefly) so the first
// paint is already in that language; English needs no wait.
void localeReady().then(() => {
  root.render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
});
