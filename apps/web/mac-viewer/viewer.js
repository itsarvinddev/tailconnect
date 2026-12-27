import RFB from '@novnc/novnc';
import UI from 'novnc-release/app/ui.js';
import { initLogging } from 'novnc-release/core/util/logging.js';

const SIGN_IN_TIMEOUT_MS = 120_000;

initLogging('none');

function start() {
  const dashboard = document.documentElement.dataset.dashboard;
  const connection = document.getElementById('connection');
  const ticket = location.hash.slice(1);
  history.replaceState(null, '', '/');
  if (
    !window.isSecureContext ||
    !crypto.subtle ||
    window.parent === window ||
    !dashboard ||
    dashboard === location.origin ||
    !/^[A-Za-z0-9_-]{43}$/.test(ticket)
  ) {
    throw new Error('Unavailable frame');
  }

  const rfb = new RFB(document.getElementById('screen'), `ws://${location.host}/stream`, {
    shared: true,
    wsProtocols: [`tailconnect.${ticket}`],
  });
  rfb.scaleViewport = true;
  rfb.resizeSession = false;
  UI.rfb = rfb;
  // UI.credentials calls UI.showStatus, which expects omitted #noVNC_status DOM elements.
  UI.showStatus = () => {};
  const form = document.querySelector('#noVNC_credentials_dlg form');
  const submit = document.getElementById('noVNC_credentials_button');
  form.addEventListener('submit', (event) => event.preventDefault());
  submit.addEventListener('click', UI.setCredentials);
  submit.addEventListener('click', () => {
    // noVNC 1.7 UI.setCredentials caches the submitted password on UI.reconnectPassword.
    UI.reconnectPassword = null;
    form.reset();
    connection.textContent = 'Signing in…';
  });
  function clearSignIn() {
    // RFB retains submitted credentials on _rfbCredentials after handshake.
    rfb._rfbCredentials = {};
    UI.reconnectPassword = null;
    form.reset();
    document.getElementById('noVNC_credentials_dlg').classList.remove('noVNC_open');
  }
  const deadline = setTimeout(() => {
    clearSignIn();
    rfb.disconnect();
  }, SIGN_IN_TIMEOUT_MS);
  let connected = false;
  rfb.addEventListener('credentialsrequired', UI.credentials);
  rfb.addEventListener('connect', () => {
    clearTimeout(deadline);
    connected = true;
    clearSignIn();
    connection.hidden = true;
    rfb.focus();
    parent.postMessage('tailconnect:connected', dashboard);
  });
  rfb.addEventListener('disconnect', () => {
    clearTimeout(deadline);
    clearSignIn();
    connection.textContent = connected ? 'Session ended.' : 'Could not sign in to this Mac.';
    connection.hidden = false;
    if (!connected) parent.postMessage('tailconnect:failed', dashboard);
  });
  window.addEventListener('pagehide', () => {
    clearSignIn();
    rfb.disconnect();
  });
}

try {
  start();
} catch {
  document.getElementById('connection').textContent = 'Unable to start the Mac session.';
  const dashboard = document.documentElement.dataset.dashboard;
  if (dashboard) parent.postMessage('tailconnect:failed', dashboard);
}
