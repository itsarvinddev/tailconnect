export const MAX_RELATIVE_PATH_DEPTH = 32;
export const MAX_RELATIVE_PATH_BYTES = 1024;
export const MAX_SEGMENT_BYTES = 255;
export const MAX_DROP_ENTRIES = 10_000;

export interface DroppedFile {
  file: File;
  relativePath: string;
}

interface EntryLike {
  isFile: boolean;
  isDirectory: boolean;
  name: string;
  fullPath?: string;
}

interface FileEntryLike extends EntryLike {
  file: (success: (file: File) => void, error?: (err: unknown) => void) => void;
}

interface DirectoryReaderLike {
  readEntries: (success: (entries: EntryLike[]) => void, error?: (err: unknown) => void) => void;
}

interface DirectoryEntryLike extends EntryLike {
  createReader: () => DirectoryReaderLike;
}

function isDirectoryEntry(entry: EntryLike): entry is DirectoryEntryLike {
  return (
    entry.isDirectory === true && typeof (entry as DirectoryEntryLike).createReader === 'function'
  );
}

function isFileEntry(entry: EntryLike): entry is FileEntryLike {
  return entry.isFile === true && typeof (entry as FileEntryLike).file === 'function';
}

export function validateSegment(segment: string): string | null {
  if (!segment || segment === '.' || segment === '..') return 'invalid path segment';
  if (new TextEncoder().encode(segment).byteLength > MAX_SEGMENT_BYTES)
    return 'path segment is too long';
  if (
    /[<>"|?*]/.test(segment) ||
    /[. ]$/.test(segment) ||
    /^(?:CON|PRN|AUX|NUL|COM[1-9]|LPT[1-9])(?:\.|$)/i.test(segment)
  )
    return 'reserved file name';
  if (segment.includes(':')) return 'colons are not allowed in file names';
  for (let i = 0; i < segment.length; i++) {
    const code = segment.charCodeAt(i);
    if (code < 32 || code === 127) return 'control characters are not allowed in file names';
  }
  return null;
}

export function validateRelativePath(path: string): string | null {
  if (!path) return 'path is empty';
  if (new TextEncoder().encode(path).byteLength > MAX_RELATIVE_PATH_BYTES)
    return 'path is too long';
  if (path.includes('\\')) return 'backslashes are not allowed';
  if (path.startsWith('/') || path.endsWith('/')) return 'path must be relative';
  const segments = path.split('/');
  if (segments.length > MAX_RELATIVE_PATH_DEPTH) return 'folder nesting is too deep';
  for (const segment of segments) {
    const problem = validateSegment(segment);
    if (problem) return problem;
  }
  return null;
}

function readFile(entry: FileEntryLike): Promise<File | null> {
  return new Promise((resolve) => {
    try {
      entry.file(
        (file) => resolve(file),
        () => resolve(null),
      );
    } catch {
      resolve(null);
    }
  });
}

function readAllEntries(reader: DirectoryReaderLike): Promise<EntryLike[]> {
  return new Promise((resolve) => {
    const all: EntryLike[] = [];
    // readEntries() caps batches (100 in Chromium) and signals completion with an empty batch.
    const readBatch = () => {
      try {
        reader.readEntries(
          (batch) => {
            if (!batch || batch.length === 0) {
              resolve(all);
              return;
            }
            all.push(...batch);
            if (all.length > MAX_DROP_ENTRIES) {
              resolve(all.slice(0, MAX_DROP_ENTRIES));
              return;
            }
            readBatch();
          },
          () => resolve(all),
        );
      } catch {
        resolve(all);
      }
    };
    readBatch();
  });
}

async function walk(
  entry: EntryLike,
  prefix: string,
  depth: number,
  out: DroppedFile[],
): Promise<void> {
  if (depth > MAX_RELATIVE_PATH_DEPTH || out.length >= MAX_DROP_ENTRIES) return;

  if (isFileEntry(entry)) {
    const relativePath = prefix ? `${prefix}/${entry.name}` : '';
    if (relativePath && validateRelativePath(relativePath)) return;
    const file = await readFile(entry);
    if (file) out.push({ file, relativePath });
    return;
  }

  if (!isDirectoryEntry(entry)) return;
  const nextPrefix = prefix ? `${prefix}/${entry.name}` : entry.name;
  if (validateRelativePath(nextPrefix)) return;

  const children = await readAllEntries(entry.createReader());
  for (const child of children) {
    await walk(child, nextPrefix, depth + 1, out);
  }
}

export async function collectDroppedFiles(dataTransfer: DataTransfer): Promise<DroppedFile[]> {
  const out: DroppedFile[] = [];

  const items = typeof dataTransfer.items === 'object' ? Array.from(dataTransfer.items ?? []) : [];
  const entries: EntryLike[] = [];
  for (const item of items) {
    if (item.kind !== 'file') continue;
    const getter = (item as DataTransferItem & { webkitGetAsEntry?: () => EntryLike | null })
      .webkitGetAsEntry;
    if (typeof getter !== 'function') continue;
    const entry = getter.call(item);
    if (entry) entries.push(entry);
  }

  if (entries.length > 0) {
    for (const entry of entries) {
      await walk(entry, '', 0, out);
    }
    return out;
  }

  for (const file of Array.from(dataTransfer.files ?? [])) {
    out.push({ file, relativePath: '' });
  }
  return out;
}

export function summarizeDrop(files: DroppedFile[]): { fileCount: number; folderCount: number } {
  const folders = new Set<string>();
  for (const item of files) {
    const idx = item.relativePath.indexOf('/');
    if (idx > 0) folders.add(item.relativePath.slice(0, idx));
  }
  return { fileCount: files.length, folderCount: folders.size };
}
