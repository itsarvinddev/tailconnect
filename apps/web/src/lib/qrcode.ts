/**
 * Clean-room zero-dependency ISO/IEC 18004 QR Code encoder (Byte mode, ECC Level L,
 * Versions 1–10 supporting payloads up to 271 UTF-8 bytes) for TailConnect Invite & IP links.
 */

interface VersionSpec {
  version: number;
  size: number;
  dataCodewords: number;
  ecPerBlock: number;
  blocksG1: number;
  dataPerBlockG1: number;
  blocksG2: number;
  dataPerBlockG2: number;
  alignmentCenters: number[];
}

// ISO/IEC 18004 Table 9 (Error Correction Level L, Versions 1–10)
const VERSION_SPECS: VersionSpec[] = [
  {
    version: 1,
    size: 21,
    dataCodewords: 19,
    ecPerBlock: 7,
    blocksG1: 1,
    dataPerBlockG1: 19,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [],
  },
  {
    version: 2,
    size: 25,
    dataCodewords: 34,
    ecPerBlock: 10,
    blocksG1: 1,
    dataPerBlockG1: 34,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 18],
  },
  {
    version: 3,
    size: 29,
    dataCodewords: 55,
    ecPerBlock: 15,
    blocksG1: 1,
    dataPerBlockG1: 55,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 22],
  },
  {
    version: 4,
    size: 33,
    dataCodewords: 80,
    ecPerBlock: 20,
    blocksG1: 1,
    dataPerBlockG1: 80,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 26],
  },
  {
    version: 5,
    size: 37,
    dataCodewords: 108,
    ecPerBlock: 26,
    blocksG1: 1,
    dataPerBlockG1: 108,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 30],
  },
  {
    version: 6,
    size: 41,
    dataCodewords: 136,
    ecPerBlock: 18,
    blocksG1: 2,
    dataPerBlockG1: 68,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 34],
  },
  {
    version: 7,
    size: 45,
    dataCodewords: 156,
    ecPerBlock: 20,
    blocksG1: 2,
    dataPerBlockG1: 78,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 22, 38],
  },
  {
    version: 8,
    size: 49,
    dataCodewords: 194,
    ecPerBlock: 24,
    blocksG1: 2,
    dataPerBlockG1: 97,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 24, 42],
  },
  {
    version: 9,
    size: 53,
    dataCodewords: 232,
    ecPerBlock: 30,
    blocksG1: 2,
    dataPerBlockG1: 116,
    blocksG2: 0,
    dataPerBlockG2: 0,
    alignmentCenters: [6, 26, 46],
  },
  {
    version: 10,
    size: 57,
    dataCodewords: 274,
    ecPerBlock: 18,
    blocksG1: 2,
    dataPerBlockG1: 68,
    blocksG2: 2,
    dataPerBlockG2: 69,
    alignmentCenters: [6, 28, 50],
  },
];

// Version info 18-bit BCH codes for versions 7–10 (ISO/IEC 18004 Annex D)
const VERSION_INFO_BITS: Record<number, number> = {
  7: 0x07c94,
  8: 0x085bc,
  9: 0x09a99,
  10: 0x0a4d3,
};

// Precomputed GF(256) exp/log tables with primitive polynomial x^8 + x^4 + x^3 + x^2 + 1 (0x11d)
const GF_EXP = new Uint8Array(512);
const GF_LOG = new Uint8Array(256);
(() => {
  let x = 1;
  for (let i = 0; i < 255; i++) {
    GF_EXP[i] = x;
    GF_LOG[x] = i;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
  }
  for (let i = 255; i < 512; i++) {
    GF_EXP[i] = GF_EXP[i - 255];
  }
})();

function gfMul(a: number, b: number): number {
  if (a === 0 || b === 0) return 0;
  return GF_EXP[GF_LOG[a] + GF_LOG[b]];
}

function rsGeneratorPoly(degree: number): Uint8Array {
  let poly = new Uint8Array([1]);
  for (let i = 0; i < degree; i++) {
    const next = new Uint8Array(poly.length + 1);
    const factor = GF_EXP[i];
    for (let j = 0; j < poly.length; j++) {
      next[j] ^= poly[j];
      next[j + 1] ^= gfMul(poly[j], factor);
    }
    poly = next;
  }
  return poly;
}

function rsComputeECC(data: Uint8Array, ecCount: number): Uint8Array {
  const gen = rsGeneratorPoly(ecCount);
  const rem = new Uint8Array(ecCount);
  for (const byte of data) {
    const factor = byte ^ rem[0];
    for (let i = 0; i < ecCount - 1; i++) {
      rem[i] = rem[i + 1] ^ gfMul(gen[i + 1], factor);
    }
    rem[ecCount - 1] = gfMul(gen[ecCount], factor);
  }
  return rem;
}

function selectSpec(byteLen: number): VersionSpec {
  for (const spec of VERSION_SPECS) {
    const countBits = spec.version >= 10 ? 16 : 8;
    const headerBits = 4 + countBits;
    const capacityBytes = Math.floor((spec.dataCodewords * 8 - headerBits) / 8);
    if (byteLen <= capacityBytes) return spec;
  }
  throw new Error(`QR payload exceeds 271 byte limit (${byteLen} bytes)`);
}

function encodeDataCodewords(bytes: Uint8Array, spec: VersionSpec): Uint8Array {
  const bits: number[] = [];
  const pushBits = (val: number, len: number) => {
    for (let i = len - 1; i >= 0; i--) {
      bits.push((val >>> i) & 1);
    }
  };

  // Byte mode indicator (0100) + character count
  pushBits(0b0100, 4);
  pushBits(bytes.length, spec.version >= 10 ? 16 : 8);
  for (const b of bytes) {
    pushBits(b, 8);
  }

  const maxBits = spec.dataCodewords * 8;
  // Terminator (up to 4 zero bits)
  for (let i = 0; i < 4 && bits.length < maxBits; i++) {
    bits.push(0);
  }
  // Pad to byte boundary
  while (bits.length % 8 !== 0) {
    bits.push(0);
  }

  const codewords = new Uint8Array(spec.dataCodewords);
  const byteCount = bits.length / 8;
  for (let i = 0; i < byteCount; i++) {
    let v = 0;
    for (let b = 0; b < 8; b++) {
      v = (v << 1) | bits[i * 8 + b];
    }
    codewords[i] = v;
  }

  // Alternating pad bytes 0xEC, 0x11
  let padToggle = 0;
  for (let i = byteCount; i < spec.dataCodewords; i++) {
    codewords[i] = padToggle === 0 ? 0xec : 0x11;
    padToggle ^= 1;
  }
  return codewords;
}

function interleaveCodewords(data: Uint8Array, spec: VersionSpec): Uint8Array {
  const dataBlocks: Uint8Array[] = [];
  const ecBlocks: Uint8Array[] = [];
  let offset = 0;

  for (let i = 0; i < spec.blocksG1; i++) {
    const blk = data.subarray(offset, offset + spec.dataPerBlockG1);
    offset += spec.dataPerBlockG1;
    dataBlocks.push(blk);
    ecBlocks.push(rsComputeECC(blk, spec.ecPerBlock));
  }
  for (let i = 0; i < spec.blocksG2; i++) {
    const blk = data.subarray(offset, offset + spec.dataPerBlockG2);
    offset += spec.dataPerBlockG2;
    dataBlocks.push(blk);
    ecBlocks.push(rsComputeECC(blk, spec.ecPerBlock));
  }

  const totalBlocks = spec.blocksG1 + spec.blocksG2;
  const maxDataLen = Math.max(spec.dataPerBlockG1, spec.dataPerBlockG2);
  const out = new Uint8Array(spec.dataCodewords + totalBlocks * spec.ecPerBlock);
  let pos = 0;

  for (let col = 0; col < maxDataLen; col++) {
    for (const blk of dataBlocks) {
      if (col < blk.length) out[pos++] = blk[col];
    }
  }
  for (let col = 0; col < spec.ecPerBlock; col++) {
    for (const ec of ecBlocks) {
      out[pos++] = ec[col];
    }
  }
  return out;
}

function computeFormatBits(mask: number): number {
  // Error Correction Level L indicator = 01 (2 bits) + 3-bit mask pattern
  const data = (0b01 << 3) | (mask & 0b111);
  let rem = data << 10;
  const poly = 0x537;
  for (let i = 14; i >= 10; i--) {
    if ((rem >>> i) & 1) {
      rem ^= poly << (i - 10);
    }
  }
  return ((data << 10) | rem) ^ 0x5412;
}

function maskCondition(mask: number, r: number, c: number): boolean {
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
}

function computePenalty(grid: boolean[][]): number {
  const n = grid.length;
  let penalty = 0;

  // Rule 1: adjacent modules in row/col with same color
  for (let r = 0; r < n; r++) {
    let runLen = 1;
    for (let c = 1; c < n; c++) {
      if (grid[r][c] === grid[r][c - 1]) {
        runLen++;
        if (runLen === 5) penalty += 3;
        else if (runLen > 5) penalty += 1;
      } else {
        runLen = 1;
      }
    }
  }
  for (let c = 0; c < n; c++) {
    let runLen = 1;
    for (let r = 1; r < n; r++) {
      if (grid[r][c] === grid[r - 1][c]) {
        runLen++;
        if (runLen === 5) penalty += 3;
        else if (runLen > 5) penalty += 1;
      } else {
        runLen = 1;
      }
    }
  }

  // Rule 2: 2x2 blocks of same color
  for (let r = 0; r < n - 1; r++) {
    for (let c = 0; c < n - 1; c++) {
      const v = grid[r][c];
      if (grid[r][c + 1] === v && grid[r + 1][c] === v && grid[r + 1][c + 1] === v) {
        penalty += 3;
      }
    }
  }

  // Rule 4: dark module balance
  let dark = 0;
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) {
      if (grid[r][c]) dark++;
    }
  }
  const pct = (dark * 100) / (n * n);
  penalty += Math.floor(Math.abs(pct - 50) / 5) * 10;
  return penalty;
}

/**
 * Generates an ISO/IEC 18004 QR boolean matrix (`true` = dark module) for text.
 */
export function generateQRMatrix(text: string): boolean[][] {
  const bytes = new TextEncoder().encode(text);
  const spec = selectSpec(bytes.length);
  const size = spec.size;

  const data = encodeDataCodewords(bytes, spec);
  const finalCodewords = interleaveCodewords(data, spec);

  const base: boolean[][] = Array.from({ length: size }, () => Array<boolean>(size).fill(false));
  const reserved: boolean[][] = Array.from({ length: size }, () =>
    Array<boolean>(size).fill(false),
  );

  const setFixed = (r: number, c: number, dark: boolean) => {
    if (r < 0 || r >= size || c < 0 || c >= size) return;
    base[r][c] = dark;
    reserved[r][c] = true;
  };

  // Finder patterns + 1-module separators
  const drawFinder = (top: number, left: number) => {
    for (let dr = -1; dr <= 7; dr++) {
      for (let dc = -1; dc <= 7; dc++) {
        const r = top + dr;
        const c = left + dc;
        if (r < 0 || r >= size || c < 0 || c >= size) continue;
        const inOuter = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6;
        const onBorder = dr === 0 || dr === 6 || dc === 0 || dc === 6;
        const inCore = dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4;
        setFixed(r, c, inOuter && (onBorder || inCore));
      }
    }
  };
  drawFinder(0, 0);
  drawFinder(0, size - 7);
  drawFinder(size - 7, 0);

  // Alignment patterns
  const centers = spec.alignmentCenters;
  for (const cr of centers) {
    for (const cc of centers) {
      if (reserved[cr][cc]) continue;
      for (let dr = -2; dr <= 2; dr++) {
        for (let dc = -2; dc <= 2; dc++) {
          const dark = Math.max(Math.abs(dr), Math.abs(dc)) !== 1;
          setFixed(cr + dr, cc + dc, dark);
        }
      }
    }
  }

  // Timing patterns
  for (let i = 8; i < size - 8; i++) {
    const dark = i % 2 === 0;
    if (!reserved[6][i]) setFixed(6, i, dark);
    if (!reserved[i][6]) setFixed(i, 6, dark);
  }

  // Reserve format info strips + mandatory dark module
  for (let i = 0; i <= 8; i++) {
    if (!reserved[8][i]) reserved[8][i] = true;
    if (!reserved[i][8]) reserved[i][8] = true;
  }
  for (let i = size - 8; i < size; i++) {
    reserved[8][i] = true;
    reserved[i][8] = true;
  }
  setFixed(4 * spec.version + 9, 8, true);

  // Version info blocks (Versions 7–10)
  const vBits = VERSION_INFO_BITS[spec.version];
  if (vBits !== undefined) {
    for (let i = 0; i < 18; i++) {
      const dark = ((vBits >>> i) & 1) === 1;
      const r = Math.floor(i / 3);
      const c = size - 11 + (i % 3);
      setFixed(r, c, dark);
      setFixed(c, r, dark);
    }
  }

  // Place interleaved data + EC bits in standard upward/downward zigzag columns
  let bitIdx = 0;
  const totalBits = finalCodewords.length * 8;
  let upward = true;
  for (let col = size - 1; col >= 1; col -= 2) {
    if (col === 6) col--; // Skip vertical timing column
    for (let step = 0; step < size; step++) {
      const row = upward ? size - 1 - step : step;
      for (const dc of [0, -1]) {
        const c = col + dc;
        if (reserved[row][c]) continue;
        let dark = false;
        if (bitIdx < totalBits) {
          const byteVal = finalCodewords[bitIdx >>> 3];
          dark = ((byteVal >>> (7 - (bitIdx & 7))) & 1) === 1;
          bitIdx++;
        }
        base[row][c] = dark;
      }
    }
    upward = !upward;
  }

  // Evaluate all 8 mask patterns and pick the lowest penalty score
  let bestGrid = base;
  let bestScore = Number.POSITIVE_INFINITY;

  for (let mask = 0; mask < 8; mask++) {
    const candidate = base.map((row, r) =>
      row.map((val, c) => (reserved[r][c] ? val : maskCondition(mask, r, c) ? !val : val)),
    );

    const fmt = computeFormatBits(mask);
    // Horizontal format strip (row 8) & vertical format strip (col 8)
    for (let i = 0; i < 15; i++) {
      const dark = ((fmt >>> i) & 1) === 1;
      // Copy 1: around top-left finder
      if (i < 6) candidate[i][8] = dark;
      else if (i < 8) candidate[i + 1][8] = dark;
      else candidate[8][14 - i + (i >= 9 ? 0 : 1)] = dark;

      // Copy 2: top-right & bottom-left
      if (i < 8) candidate[8][size - 1 - i] = dark;
      else candidate[size - 15 + i][8] = dark;
    }

    const score = computePenalty(candidate);
    if (score < bestScore) {
      bestScore = score;
      bestGrid = candidate;
    }
  }

  return bestGrid;
}

/**
 * Converts a QR boolean matrix into a compact SVG path (`d` attribute) with a
 * 4-module quiet zone so the caller can render crisp inline `<svg>` QR codes.
 */
export function qrMatrixToSVG(
  matrix: boolean[][],
  quietZone = 4,
): { viewBoxSize: number; path: string } {
  const n = matrix.length;
  const viewBoxSize = n + quietZone * 2;
  const cmds: string[] = [];
  for (let r = 0; r < n; r++) {
    for (let c = 0; c < n; c++) {
      if (matrix[r][c]) {
        cmds.push(`M${c + quietZone},${r + quietZone}h1v1h-1z`);
      }
    }
  }
  return { viewBoxSize, path: cmds.join('') };
}
