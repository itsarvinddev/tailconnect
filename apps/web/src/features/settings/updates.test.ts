import { describe, expect, test } from 'bun:test';
import type { UpdateCheckResponse } from '@tailconnect/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { installFailureKey, installReasonKey } from '../../components/capture/UpdateInstallerPanel';
import { apiErrorText } from '../../lib/errorText';
import { setLocale } from '../../lib/i18n';
import { checkFailureKey, UpdateCheckFailure } from './Updates';

const failed: UpdateCheckResponse = {
  current_version: 'v0.2.21',
  update_available: false,
  disabled: false,
  checked_at: '2026-12-23T00:00:00Z',
  error: 'The update server took too long to answer. Try again.',
  error_code: 'timeout',
};

describe('update check failures', () => {
  test('show one translated sentence and a retry button', () => {
    setLocale('en');
    const html = renderToStaticMarkup(
      createElement(UpdateCheckFailure, { info: failed, retry() {} }),
    );
    expect(html).toContain('The update server took too long to answer.');
    expect(html).toContain('<button');
    expect(html).not.toContain('Try again.');
    expect(html).not.toContain('github');
  });

  test('fall back to the general message for codes this build does not know', () => {
    expect(checkFailureKey('something_new')).toBe('settings.checkError');
    expect(checkFailureKey()).toBe('settings.checkError');
  });

  test('installation problems never reuse the host text', () => {
    expect(installFailureKey('rolled_back')).toBe('settings.update.rolledBack');
    expect(installFailureKey('failed', 'bad_signature')).toBe('settings.update.signature');
    expect(installFailureKey('failed', 'whatever')).toBe('settings.update.installFailed');
    expect(installReasonKey('restart_required')).toBe('settings.update.restart');
  });
});

describe('API error text', () => {
  test('known codes and unexplained statuses become plain sentences', () => {
    setLocale('en');
    expect(apiErrorText(403, 'invalid_pin', 'invalid room PIN')).toContain('That PIN');
    expect(apiErrorText(502)).not.toContain('502');
    expect(apiErrorText(409, 'other', 'A plain host sentence.')).toBe('A plain host sentence.');
  });
});
