import { describe, expect, test } from 'bun:test';
import { type ComponentProps, createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { t } from '../../../lib/i18n';
import { sessionStatus } from '../sessionHelpers';
import { SessionHeader } from './SessionHeader';

type HeaderState = ComponentProps<typeof SessionHeader> & Parameters<typeof sessionStatus>[0];

function header(overrides: Partial<HeaderState> = {}) {
  return renderToStaticMarkup(
    createElement(SessionHeader, {
      target: 'Studio Mac',
      statusKey: sessionStatus({
        sharing: false,
        viewing: true,
        waiting: false,
        connecting: false,
        reconnecting: false,
        canControl: false,
        controlling: false,
        waitingForShare: false,
        people: 2,
        ...overrides,
      }),
      link: '',
      rttMs: null,
      people: 2,
      drawer: null,
      onOpen: () => {},
      recordingSec: null,
      requested: false,
      t,
      ...overrides,
    }),
  );
}

describe('session header', () => {
  test('keeps the target visible and omits unmeasured latency during connection', () => {
    const html = header({ connecting: true });
    expect(html).toContain('Studio Mac');
    expect(html).toContain(t('call.connecting'));
    expect(html).not.toContain('0 ms');
    expect(html).not.toContain(t('session.viewOnly'));
    expect(header({ connecting: true, reconnecting: true })).toContain(t('call.reconnecting'));
  });

  test('distinguishes view-only, active and paused control', () => {
    expect(header()).toContain(t('session.viewOnly'));
    expect(header({ canControl: true, controlling: true })).toContain(t('session.controlOn'));
    const paused = header({ canControl: true, controlling: false });
    expect(paused).toContain(t('session.controlPaused'));
    expect(paused).not.toContain(t('session.viewOnly'));
  });

  test('reports the actual people count, path and latency in accessible shortcuts', () => {
    const html = header({ people: 4, link: t('hud.relay'), rttMs: 27, drawer: 'stats' });
    expect(html).toContain(`4<span class="sr-only">${t('call.people')}</span>`);
    expect(html).toContain(`title="${t('hud.title')} · ${t('hud.relay')} · 27 ms"`);
    expect(html).toContain('aria-expanded="true"');
  });
});
