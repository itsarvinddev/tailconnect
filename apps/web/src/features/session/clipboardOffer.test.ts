import { describe, expect, test } from 'bun:test';
import type { TransferRecord } from '@tailconnect/protocol';
import {
  CLIPBOARD_OFFER_BATCH_MS,
  CLIPBOARD_OFFER_TTL_MS,
  type ClipboardOfferState,
  clipboardOfferReducer,
  clipboardOfferTotalBytes,
  initialClipboardOfferState,
} from './clipboardOffer';

function transfer(id: string, overrides: Partial<TransferRecord> = {}): TransferRecord {
  return {
    id,
    sender_peer_id: 'p_host',
    sender_name: 'Studio',
    safe_file_name: `${id}.pdf`,
    size_bytes: 1024,
    mime_type: 'application/pdf',
    bytes_transferred: 1024,
    status: 'completed',
    origin: 'clipboard',
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  };
}

function arrive(state: ClipboardOfferState, tr: TransferRecord, now: number) {
  return clipboardOfferReducer(state, { type: 'arrive', transfer: tr, now });
}

describe('clipboard download offer', () => {
  test('only completed clipboard-origin transfers raise an offer', () => {
    const base = initialClipboardOfferState;
    expect(arrive(base, transfer('a', { origin: undefined }), 0).offer).toBeNull();
    expect(arrive(base, transfer('a', { status: 'in_progress' }), 0).offer).toBeNull();
    const state = arrive(base, transfer('a'), 0);
    expect(state.offer?.transfers.map((t) => t.id)).toEqual(['a']);
    expect(state.offer?.hostName).toBe('Studio');
  });

  test('a later copy replaces the current offer', () => {
    let state = arrive(initialClipboardOfferState, transfer('a'), 0);
    state = arrive(state, transfer('b'), CLIPBOARD_OFFER_BATCH_MS + 1);
    expect(state.offer?.transfers.map((t) => t.id)).toEqual(['b']);
  });

  test('files copied together are grouped and totalled', () => {
    let state = arrive(initialClipboardOfferState, transfer('a', { size_bytes: 1000 }), 0);
    state = arrive(state, transfer('b', { size_bytes: 500 }), 200);
    state = arrive(state, transfer('c', { size_bytes: 250 }), 400);
    expect(state.offer?.transfers.map((t) => t.id)).toEqual(['a', 'b', 'c']);
    expect(state.offer && clipboardOfferTotalBytes(state.offer)).toBe(1750);
  });

  test('the same transfer delivered twice is offered once', () => {
    let state = arrive(initialClipboardOfferState, transfer('a'), 0);
    const again = arrive(state, transfer('a'), 10);
    expect(again).toBe(state);
    state = clipboardOfferReducer(state, { type: 'dismiss' });
    expect(arrive(state, transfer('a'), 20).offer).toBeNull();
  });

  test('expires after the TTL measured from the latest file', () => {
    let state = arrive(initialClipboardOfferState, transfer('a'), 0);
    state = arrive(state, transfer('b'), 1000);
    expect(
      clipboardOfferReducer(state, { type: 'expire', now: CLIPBOARD_OFFER_TTL_MS }).offer,
    ).not.toBeNull();
    expect(
      clipboardOfferReducer(state, { type: 'expire', now: 1000 + CLIPBOARD_OFFER_TTL_MS }).offer,
    ).toBeNull();
  });

  test('dismiss hides the offer', () => {
    const state = arrive(initialClipboardOfferState, transfer('a'), 0);
    expect(clipboardOfferReducer(state, { type: 'dismiss' }).offer).toBeNull();
  });
});
