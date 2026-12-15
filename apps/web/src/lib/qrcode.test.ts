import { describe, expect, test } from 'bun:test';
import { generateQRMatrix, qrMatrixToSVG } from './qrcode';

function assertFinderPattern(matrix: boolean[][], top: number, left: number) {
  for (let dr = 0; dr < 7; dr++) {
    for (let dc = 0; dc < 7; dc++) {
      const onBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6;
      const inCore = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4;
      expect(matrix[top + dr][left + dc]).toBe(onBorder || inCore);
    }
  }
}

describe('clean-room ISO/IEC 18004 QR generator', () => {
  test('encodes short text as Version 1 (21x21) with valid finder & timing patterns', () => {
    const m = generateQRMatrix('HELLO');
    expect(m.length).toBe(21);
    expect(m[0].length).toBe(21);
    assertFinderPattern(m, 0, 0);
    assertFinderPattern(m, 0, 14);
    assertFinderPattern(m, 14, 0);
    // Timing patterns
    for (let i = 8; i < 13; i++) {
      expect(m[6][i]).toBe(i % 2 === 0);
      expect(m[i][6]).toBe(i % 2 === 0);
    }
    // Mandatory dark module at (4*v + 9, 8) = (13, 8)
    expect(m[13][8]).toBe(true);
  });

  test('encodes realistic TailConnect MagicDNS and Direct-IP invite URLs cleanly', () => {
    const dnsUrl =
      'https://tailassist.tailabc123.ts.net/?room=rm_ExampleRoom&token=g_ExampleGuestToken001';
    const ipUrl = 'http://100.64.2.76/?room=rm_ExampleRoom&token=g_ExampleGuestToken001';

    for (const url of [dnsUrl, ipUrl]) {
      const m = generateQRMatrix(url);
      const n = m.length;
      expect((n - 17) % 4).toBe(0);
      assertFinderPattern(m, 0, 0);
      assertFinderPattern(m, 0, n - 7);
      assertFinderPattern(m, n - 7, 0);

      const svg = qrMatrixToSVG(m, 4);
      expect(svg.viewBoxSize).toBe(n + 8);
      expect(svg.path.startsWith('M')).toBe(true);
      expect(svg.path.length).toBeGreaterThan(200);
    }
  });

  test('handles long Version 10 payload and rejects oversize input', () => {
    const longPayload = `https://tailassist.tailabc123.ts.net/?room=rm_1234&pad=${'a'.repeat(200)}`;
    const m = generateQRMatrix(longPayload);
    expect(m.length).toBe(57); // Version 10 = 17 + 4*10
    expect(m[49][8]).toBe(true); // 4*10 + 9 = 49

    expect(() => generateQRMatrix('x'.repeat(300))).toThrow();
  });

  test('round-trip decodes format strips and byte-mode payload from Version 1 matrix', () => {
    const text = 'http://100.64.2.76';
    const m = generateQRMatrix(text);
    const n = m.length; // 21 (Version 1-L, 19 data bytes + 7 EC bytes, 17-byte capacity -> Version 2 = 25x25)
    expect(n).toBe(25);

    // Read Copy 1 format bits (bits 0..14)
    let fmt1 = 0;
    for (let i = 0; i < 15; i++) {
      let bit = false;
      if (i < 6) bit = m[i][8];
      else if (i < 8) bit = m[i + 1][8];
      else bit = m[8][14 - i + (i >= 9 ? 0 : 1)];
      if (bit) fmt1 |= 1 << i;
    }
    // Read Copy 2 format bits (bits 0..14)
    let fmt2 = 0;
    for (let i = 0; i < 15; i++) {
      const bit = i < 8 ? m[8][n - 1 - i] : m[n - 15 + i][8];
      if (bit) fmt2 |= 1 << i;
    }
    // Both format copies MUST match identically
    expect(fmt1).toBe(fmt2);

    const unmaskedFmt = fmt1 ^ 0x5412;
    const ecLevel = (unmaskedFmt >>> 13) & 0b11;
    const mask = (unmaskedFmt >>> 10) & 0b111;
    expect(ecLevel).toBe(0b01); // Level L

    // Verify Version 2 alignment pattern at (18, 18)
    expect(m[18][18]).toBe(true);
    expect(m[17][18]).toBe(false);
    expect(m[16][18]).toBe(true);

    // Reconstruct reserved mask for Version 2 (25x25) and decode zigzag byte stream
    const isReserved = (r: number, c: number): boolean => {
      if (r <= 8 && c <= 8) return true;
      if (r <= 8 && c >= n - 8) return true;
      if (r >= n - 8 && c <= 8) return true;
      if (r === 6 || c === 6) return true;
      if (r >= 16 && r <= 20 && c >= 16 && c <= 20) return true;
      return false;
    };
    const maskFn = (r: number, c: number): boolean => {
      switch (mask) {
        case 0:
          return (r + c) % 2 === 0;
        case 1:
          return r % 2 === 0;
        case 2:
          return c % 3 === 0;
        case 3:
          return (r + c) % 3 === 0;
        case 4:
          return (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0;
        case 5:
          return ((r * c) % 2) + ((r * c) % 3) === 0;
        case 6:
          return (((r * c) % 2) + ((r * c) % 3)) % 2 === 0;
        default:
          return (((r + c) % 2) + ((r * c) % 3)) % 2 === 0;
      }
    };

    const bits: number[] = [];
    let upward = true;
    for (let col = n - 1; col >= 1; col -= 2) {
      if (col === 6) col--;
      for (let step = 0; step < n; step++) {
        const row = upward ? n - 1 - step : step;
        for (const dc of [0, -1]) {
          const c = col + dc;
          if (isReserved(row, c)) continue;
          const v = m[row][c] !== maskFn(row, c);
          bits.push(v ? 1 : 0);
        }
      }
      upward = !upward;
    }

    const readBits = (start: number, count: number): number => {
      let v = 0;
      for (let i = 0; i < count; i++) v = (v << 1) | bits[start + i];
      return v;
    };

    expect(readBits(0, 4)).toBe(0b0100); // Byte mode
    const len = readBits(4, 8);
    expect(len).toBe(text.length);
    const decodedBytes = new Uint8Array(len);
    for (let i = 0; i < len; i++) {
      decodedBytes[i] = readBits(12 + i * 8, 8);
    }
    expect(new TextDecoder().decode(decodedBytes)).toBe(text);
  });
});
