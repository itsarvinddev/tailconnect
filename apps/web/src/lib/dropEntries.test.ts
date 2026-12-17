import { describe, expect, test } from 'bun:test';
import {
  collectDroppedFiles,
  MAX_RELATIVE_PATH_BYTES,
  MAX_RELATIVE_PATH_DEPTH,
  MAX_SEGMENT_BYTES,
  summarizeDrop,
  validateRelativePath,
  validateSegment,
} from './dropEntries';

function fileEntry(name: string, file: File): unknown {
  return {
    isFile: true,
    isDirectory: false,
    name,
    file: (success: (f: File) => void) => success(file),
  };
}

function dirEntry(name: string, children: unknown[]): unknown {
  return {
    isFile: false,
    isDirectory: true,
    name,
    createReader: () => {
      let served = false;
      return {
        readEntries: (success: (batch: unknown[]) => void) => {
          if (served) {
            success([]);
            return;
          }
          served = true;
          success(children);
        },
      };
    },
  };
}

function dataTransfer(items: unknown[], files: File[] = []): DataTransfer {
  return {
    items: items.map((entry) => ({
      kind: 'file',
      webkitGetAsEntry: () => entry,
    })),
    files,
  } as unknown as DataTransfer;
}

describe('validateSegment', () => {
  test('accepts ordinary names and UTF-8 byte lengths within limit', () => {
    for (const name of [
      'a.png',
      'My File.txt',
      'файл.doc',
      'a'.repeat(MAX_SEGMENT_BYTES),
      'é'.repeat(Math.floor(MAX_SEGMENT_BYTES / 2)),
    ]) {
      expect(validateSegment(name)).toBeNull();
    }
  });

  test('rejects unsafe, reserved Windows, and overlong UTF-8 names', () => {
    for (const name of [
      '',
      '.',
      '..',
      'a:b',
      'bad\x00name',
      'x'.repeat(MAX_SEGMENT_BYTES + 1),
      'é'.repeat(128),
      'CON',
      'CON.txt',
      'nul.log',
      'PRN',
      'AUX.dat',
      'COM1',
      'com9.txt',
      'LPT1.bin',
      'trailing.',
      'trailing ',
      'a<b.txt',
      'a|b.txt',
      'a?b.txt',
      'a*b.txt',
    ]) {
      expect(validateSegment(name)).not.toBeNull();
    }
  });
});

describe('validateRelativePath', () => {
  test('accepts nested relative paths', () => {
    expect(validateRelativePath('a.png')).toBeNull();
    expect(validateRelativePath('trip/2026/a.png')).toBeNull();
  });

  test('rejects traversal, absolute, over-deep, and overlong UTF-8 paths', () => {
    const utf8OverlongPath = Array.from({ length: 5 }, () => 'é'.repeat(110)).join('/');
    expect(new TextEncoder().encode(utf8OverlongPath).byteLength).toBeGreaterThan(
      MAX_RELATIVE_PATH_BYTES,
    );

    for (const path of [
      '',
      '/abs',
      'trailing/',
      'back\\slash',
      '../escape',
      'a/../../escape',
      'folder/CON.txt',
      utf8OverlongPath,
      Array.from({ length: MAX_RELATIVE_PATH_DEPTH + 1 }, (_, i) => `d${i}`).join('/'),
    ]) {
      expect(validateRelativePath(path)).not.toBeNull();
    }
  });
});

describe('collectDroppedFiles', () => {
  test('returns a flat file with an empty relative path', async () => {
    const file = new File(['x'], 'a.png', { type: 'image/png' });
    const result = await collectDroppedFiles(dataTransfer([fileEntry('a.png', file)]));
    expect(result).toHaveLength(1);
    expect(result[0].file).toBe(file);
    expect(result[0].relativePath).toBe('');
  });

  test('recurses into folders and preserves structure', async () => {
    const a = new File(['a'], 'a.png');
    const b = new File(['b'], 'b.png');
    const tree = dirEntry('trip', [
      dirEntry('2026', [fileEntry('a.png', a)]),
      fileEntry('b.png', b),
    ]);

    const result = await collectDroppedFiles(dataTransfer([tree]));
    const paths = result.map((r) => r.relativePath).sort();
    expect(paths).toEqual(['trip/2026/a.png', 'trip/b.png']);
  });

  test('drains a directory reader that returns batches', async () => {
    const file = new File(['x'], 'a.png');
    const tree = dirEntry('root', [fileEntry('a.png', file)]);
    const result = await collectDroppedFiles(dataTransfer([tree]));
    expect(result).toHaveLength(1);
    expect(result[0].relativePath).toBe('root/a.png');
  });

  test('skips entries the host would reject', async () => {
    const good = new File(['g'], 'good.png');
    const bad = new File(['b'], 'bad:name.png');
    const reserved = new File(['r'], 'CON.txt');
    const tree = dirEntry('root', [
      fileEntry('good.png', good),
      fileEntry('bad:name.png', bad),
      fileEntry('CON.txt', reserved),
    ]);

    const result = await collectDroppedFiles(dataTransfer([tree]));
    expect(result.map((r) => r.relativePath)).toEqual(['root/good.png']);
  });

  test('skips folders nested beyond the host depth limit', async () => {
    let entry: unknown = fileEntry('deep.png', new File(['x'], 'deep.png'));
    for (let i = 0; i <= MAX_RELATIVE_PATH_DEPTH; i++) {
      entry = dirEntry(`d${i}`, [entry]);
    }
    const result = await collectDroppedFiles(dataTransfer([entry]));
    expect(result).toHaveLength(0);
  });

  test('does not fall back to directory pseudo-File when an empty folder is dropped', async () => {
    const bogusDirPseudoFile = new File([], 'empty-folder', { type: '' });
    const result = await collectDroppedFiles(
      dataTransfer([dirEntry('empty-folder', [])], [bogusDirPseudoFile]),
    );
    expect(result).toEqual([]);
  });

  test('does not fall back to directory pseudo-File when all folder entries are filtered out', async () => {
    const bogusDirPseudoFile = new File([], 'filtered-folder', { type: '' });
    const tree = dirEntry('filtered-folder', [fileEntry('CON.txt', new File(['x'], 'CON.txt'))]);
    const result = await collectDroppedFiles(dataTransfer([tree], [bogusDirPseudoFile]));
    expect(result).toEqual([]);
  });

  test('falls back to dataTransfer.files when entries are unavailable', async () => {
    const file = new File(['x'], 'a.png');
    const dt = { items: [], files: [file] } as unknown as DataTransfer;
    const result = await collectDroppedFiles(dt);
    expect(result).toEqual([{ file, relativePath: '' }]);
  });

  test('falls back when webkitGetAsEntry yields no entries', async () => {
    const file = new File(['x'], 'a.png');
    const dt = {
      items: [{ kind: 'file', webkitGetAsEntry: () => null }],
      files: [file],
    } as unknown as DataTransfer;
    const result = await collectDroppedFiles(dt);
    expect(result).toEqual([{ file, relativePath: '' }]);
  });
});

describe('summarizeDrop', () => {
  test('counts files and top-level folders', () => {
    const file = new File(['x'], 'a.png');
    expect(
      summarizeDrop([
        { file, relativePath: '' },
        { file, relativePath: 'trip/a.png' },
        { file, relativePath: 'trip/2026/b.png' },
        { file, relativePath: 'docs/c.pdf' },
      ]),
    ).toEqual({ fileCount: 4, folderCount: 2 });
  });
});
