import { describe, expect, test } from 'bun:test';
import type { ApprovalState } from '@tailconnect/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { t } from '../../lib/i18n';
import { GuestJoinView } from './GuestJoinView';

function invitation(approval?: ApprovalState) {
  return renderToStaticMarkup(
    createElement(GuestJoinView, {
      roomId: 'rm_example',
      token: 'example',
      remoteHostLabel: 'Studio Mac',
      directRemote: true,
      initialDisplayName: 'Maya',
      initialParticipantId: approval && 'p_example',
      initialApprovalState: approval,
      onExitGuestMode: () => {},
    }),
  );
}

describe('guest invitation', () => {
  test('checks the destination before asking for a code', () => {
    const html = invitation();
    expect(html).toContain(t('join.checking'));
    expect(html).toContain(t('session.remoteSession'));
    expect(html).toContain('Studio Mac');
    expect(html).not.toContain('<form');
    expect(html).not.toContain(t('join.code'));
  });

  test('waiting identifies the caller and explains automatic admission', () => {
    const html = invitation('pending_approval');
    expect(html).toContain(t('join.joiningAs', { name: 'Maya' }));
    expect(html).toContain(t('join.waitingBody'));
    expect(html).not.toContain('<input');
    expect(html).not.toContain(t('join.checking'));
  });

  test('a closed invitation offers recovery without another join attempt', () => {
    const html = invitation('revoked');
    expect(html).toContain(t('join.declinedTitle'));
    expect(html).toContain(t('join.declinedBody'));
    expect(html).toContain(t('join.back'));
    expect(html).not.toContain('<form');
    expect(html).not.toContain(t('join.joiningAs', { name: 'Maya' }));
  });
});
