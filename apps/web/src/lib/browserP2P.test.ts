import { describe, expect, it } from 'bun:test';
import {
  buildB2BWebSocketURL,
  decodeP2PCode,
  encodeP2PCode,
  sha256FallbackHex,
  sha256Hex,
} from './browserP2P';

describe('browserP2P zero-server codes, hashing & signaling URLs', () => {
  it('round-trips TA-P2P-OFFER and TA-P2P-ANSWER codes losslessly', () => {
    const sampleSDP = 'v=0\r\no=- 123456 2 IN IP4 127.0.0.1\r\ns=-\r\na=ice-ufrag:abc\r\n';
    const offerCode = encodeP2PCode('offer', sampleSDP, 'Arvind MacBook');
    expect(offerCode.startsWith('TA-P2P-OFFER-')).toBe(true);

    const decodedOffer = decodeP2PCode(offerCode);
    expect(decodedOffer).toEqual({
      role: 'offer',
      sdp: sampleSDP,
      name: 'Arvind MacBook',
    });

    const answerCode = encodeP2PCode('answer', sampleSDP, 'Linux Chrome');
    expect(answerCode.startsWith('TA-P2P-ANSWER-')).toBe(true);
    expect(decodeP2PCode(answerCode)?.role).toBe('answer');
  });

  it('rejects malformed or tampered P2P codes cleanly', () => {
    expect(decodeP2PCode('')).toBeNull();
    expect(decodeP2PCode('TA-P2P-OFFER-!!!not-valid-base64!!!')).toBeNull();
    expect(decodeP2PCode('random-string')).toBeNull();
  });

  it('computes accurate SHA-256 hex digests via WebCrypto and pure-JS HTTP fallback', async () => {
    const sample = new TextEncoder().encode('tailassist-b2b');
    const digest = await sha256Hex(sample);
    expect(digest).toMatch(/^[0-9a-f]{64}$/);
    expect(sha256FallbackHex(sample)).toBe(digest);
    const emptyDigest = await sha256Hex(new Uint8Array(0));
    expect(emptyDigest).toBe('e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
    expect(sha256FallbackHex(new Uint8Array(0))).toBe(emptyDigest);
  });

  it('builds WSS and WS B2B signaling URLs for both host and guest roles', () => {
    expect(
      buildB2BWebSocketURL('https://signal.tailassist.dev', 'b2b_abc', {
        role: 'host',
        token: 'htok',
      }),
    ).toBe('wss://signal.tailassist.dev/api/b2b/rooms/b2b_abc/ws?role=host&token=htok');

    expect(
      buildB2BWebSocketURL('http://100.64.2.76', 'b2b_abc', {
        role: 'guest',
        token: 'gtok',
        peerId: 'bp_1',
      }),
    ).toBe('ws://100.64.2.76/api/b2b/rooms/b2b_abc/ws?role=guest&token=gtok&peer_id=bp_1');
  });
});
