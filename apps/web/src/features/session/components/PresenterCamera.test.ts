import { expect, test } from 'bun:test';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { nearControls } from '../useSessionChrome';
import { cameraPosition, PresenterCamera } from './PresenterCamera';

test('camera stays in the available area even in a very small resized stage', () => {
  expect(cameraPosition(900, 300, 1000, 400)).toEqual({ x: 0.9, y: 0.75 });
  expect(cameraPosition(-5, 888, 20, 100)).toEqual({ x: 0, y: 1 });
  expect(cameraPosition(250, 10, 0, -1)).toEqual({ x: 0, y: 0 });
});
test('camera is inline, muted, draggable and isolated from touch forwarding', () => {
  const html = renderToStaticMarkup(
    createElement(PresenterCamera, {
      presenter: { id: 'p_host', label: 'Presenter', stream: null, hasVideo: true, hasAudio: true },
      onHide: () => {},
    }),
  );
  expect(html).toContain('data-touch-ui');
  expect(html).toContain('muted=""');
  expect(html).toContain('playsInline=""');
  expect(html).toContain('Presenter');
});
test('fullscreen only reveals controls at the edges, including small windows', () => {
  expect(nearControls(12, 800)).toBeTrue();
  expect(nearControls(791, 800)).toBeTrue();
  expect(nearControls(390, 800)).toBeFalse();
  expect(nearControls(25, 70)).toBeFalse();
});

test('remote taskbar and menus stay reachable while controlling', () => {
  expect(nearControls(22, 900, true)).toBe(false);
  expect(nearControls(882, 900, true)).toBe(false);
  expect(nearControls(898, 900, true)).toBe(true);
  expect(nearControls(2, 900, true)).toBe(true);
});
