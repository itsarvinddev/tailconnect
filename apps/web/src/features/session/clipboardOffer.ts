import type { TransferRecord } from '@tailassist/protocol';

/** How long the "copied on host" pill stays up after the latest file. */
export const CLIPBOARD_OFFER_TTL_MS = 12_000;
/** Files arriving this close together came from one copy on the host. */
export const CLIPBOARD_OFFER_BATCH_MS = 1_500;
const SEEN_LIMIT = 64;

export interface ClipboardOffer {
  transfers: TransferRecord[];
  hostName: string;
  lastArrivalAt: number;
  expiresAt: number;
}

export interface ClipboardOfferState {
  offer: ClipboardOffer | null;
  /** Transfer ids already offered; the same update arrives over RTC and WebSocket. */
  seen: string[];
}

export type ClipboardOfferAction =
  | { type: 'arrive'; transfer: TransferRecord; now: number }
  | { type: 'expire'; now: number }
  | { type: 'dismiss' };

export const initialClipboardOfferState: ClipboardOfferState = { offer: null, seen: [] };

export function isClipboardOfferTransfer(tr: TransferRecord): boolean {
  return tr.origin === 'clipboard' && tr.status === 'completed';
}

export function clipboardOfferReducer(
  state: ClipboardOfferState,
  action: ClipboardOfferAction,
): ClipboardOfferState {
  switch (action.type) {
    case 'arrive': {
      const tr = action.transfer;
      if (!tr?.id || !isClipboardOfferTransfer(tr) || state.seen.includes(tr.id)) return state;
      const seen = [...state.seen, tr.id].slice(-SEEN_LIMIT);
      const { now } = action;
      const current = state.offer;
      const sameCopy =
        current !== null &&
        now < current.expiresAt &&
        now - current.lastArrivalAt <= CLIPBOARD_OFFER_BATCH_MS;
      return {
        seen,
        offer: {
          transfers: sameCopy ? [...current.transfers, tr] : [tr],
          hostName: (sameCopy && current.hostName) || tr.sender_name?.trim() || '',
          lastArrivalAt: now,
          expiresAt: now + CLIPBOARD_OFFER_TTL_MS,
        },
      };
    }
    case 'expire':
      if (!state.offer || action.now < state.offer.expiresAt) return state;
      return { ...state, offer: null };
    case 'dismiss':
      if (!state.offer) return state;
      return { ...state, offer: null };
  }
}

export function clipboardOfferTotalBytes(offer: ClipboardOffer): number {
  return offer.transfers.reduce((sum, tr) => sum + Math.max(0, tr.size_bytes || 0), 0);
}
