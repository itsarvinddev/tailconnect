import type { TransferRecord } from '@tailassist/protocol';
import { useCallback, useEffect, useReducer } from 'react';
import { clipboardOfferReducer, initialClipboardOfferState } from '../clipboardOffer';

/** Tracks the "copied on host" download pill for clipboard-origin transfers. */
export function useClipboardOffer() {
  const [state, dispatch] = useReducer(clipboardOfferReducer, initialClipboardOfferState);
  const offer = state.offer;

  useEffect(() => {
    if (!offer) return;
    const timer = window.setTimeout(
      () => dispatch({ type: 'expire', now: Date.now() }),
      Math.max(0, offer.expiresAt - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [offer]);

  const offerTransfer = useCallback((transfer: TransferRecord) => {
    dispatch({ type: 'arrive', transfer, now: Date.now() });
  }, []);
  const dismissOffer = useCallback(() => dispatch({ type: 'dismiss' }), []);

  return { clipboardOffer: offer, offerTransfer, dismissOffer };
}
