// This bundle runs only in the isolated frame. Use the upstream noVNC
// account UI directly. There is no form handler in the dashboard or Go API.
import RFB from '@novnc/novnc';
import UI from 'novnc-release/app/ui.js';
import { initLogging } from 'novnc-release/core/util/logging.js';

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
    wsProtocols: [`tailassist.${ticket}`],
  });
  rfb.scaleViewport = true;
  rfb.resizeSession = false;
  UI.rfb = rfb;
  // Use only the sign-in UI. Never display a server-supplied status message.
  UI.showStatus = () => {};
  const form = document.querySelector('#noVNC_credentials_dlg form');
  const submit = document.getElementById('noVNC_credentials_button');
  form.addEventListener('submit', (event) => event.preventDefault());
  submit.addEventListener('click', UI.setCredentials);
  submit.addEventListener('click', () => {
    // noVNC normally retains a reconnect option. This session is single-use.
    UI.reconnectPassword = null;
    form.reset();
    connection.textContent = 'Signing in…';
  });
  // noVNC 1.7 keeps the last credentials on its RFB object. Drop the
  // reference as soon as negotiation finishes, including on failure.
  function clearSignIn() {
    rfb._rfbCredentials = {};
    UI.reconnectPassword = null;
    form.reset();
    document.getElementById('noVNC_credentials_dlg').classList.remove('noVNC_open');
  }
  // A stalled server or an abandoned prompt must not retain an unfinished
  // sign-in. Let the owner make a fresh selection if the window expires.
  const deadline = setTimeout(() => {
    clearSignIn();
    rfb.disconnect();
  }, 120_000);
  let connected = false;
  rfb.addEventListener('credentialsrequired', UI.credentials);
  rfb.addEventListener('connect', () => {
    clearTimeout(deadline);
    connected = true;
    clearSignIn();
    connection.hidden = true;
    rfb.focus();
    parent.postMessage('tailassist:connected', dashboard);
  });
  rfb.addEventListener('disconnect', () => {
    clearTimeout(deadline);
    clearSignIn();
    connection.textContent = connected ? 'Session ended.' : 'Could not sign in to this Mac.';
    connection.hidden = false;
    if (!connected) parent.postMessage('tailassist:failed', dashboard);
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
  if (dashboard) parent.postMessage('tailassist:failed', dashboard);
}
