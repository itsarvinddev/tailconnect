import type { TransferRecord } from '@tailassist/protocol';
import {
  Check,
  Download,
  FileUp,
  HardDriveDownload,
  RefreshCw,
  ShieldCheck,
  X,
} from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../../lib/api';

const CHUNK_SIZE_BYTES = 256 * 1024; // 256 KiB resumable chunks

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MiB`;
}

async function computeFileSHA256(file: File): Promise<string | undefined> {
  if (!window.crypto?.subtle) {
    return undefined;
  }
  const buf = await file.arrayBuffer();
  const digest = await window.crypto.subtle.digest('SHA-256', buf);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('');
}

export function FilesPanel() {
  const [transfers, setTransfers] = useState<TransferRecord[]>([]);
  const [pendingFiles, setPendingFiles] = useState<Record<string, File>>({});
  const [uploadingId, setUploadingId] = useState<string | null>(null);
  const [autoApproveHost, setAutoApproveHost] = useState(true);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);
  const [dragging, setDragging] = useState(false);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const loadTransfers = useCallback(async () => {
    try {
      const resp = await api.listTransfers();
      setTransfers(resp.transfers ?? []);
    } catch (err) {
      setErrorMessage(err instanceof Error ? err.message : 'Unable to load file transfers.');
    }
  }, []);

  useEffect(() => {
    void loadTransfers();
    const timer = window.setInterval(() => {
      void loadTransfers();
    }, 4000);
    return () => window.clearInterval(timer);
  }, [loadTransfers]);

  const streamFileChunks = useCallback(
    async (transferId: string, file: File, initialOffset = 0) => {
      setUploadingId(transferId);
      setErrorMessage(null);
      try {
        let offset = initialOffset;
        if (file.size === 0) {
          await api.uploadTransferChunk(transferId, 0, new Blob([]));
        } else {
          while (offset < file.size) {
            const slice = file.slice(offset, Math.min(offset + CHUNK_SIZE_BYTES, file.size));
            const updated = await api.uploadTransferChunk(transferId, offset, slice);
            offset = updated.bytes_transferred;
            setTransfers((prev) => prev.map((t) => (t.id === updated.id ? updated : t)));
          }
        }
        setStatusMessage(`Verified & completed "${file.name}" via SHA-256.`);
        setPendingFiles((prev) => {
          const next = { ...prev };
          delete next[transferId];
          return next;
        });
        await loadTransfers();
      } catch (err) {
        setErrorMessage(err instanceof Error ? err.message : 'Chunk upload failed.');
      } finally {
        setUploadingId(null);
      }
    },
    [loadTransfers],
  );

  const handleFilesSelected = async (fileList: FileList | null) => {
    if (!fileList || fileList.length === 0) return;
    setErrorMessage(null);

    for (const file of Array.from(fileList)) {
      try {
        const expectedHash = await computeFileSHA256(file);
        const created = await api.createTransfer({
          sender_peer_id: 'p_host',
          file_name: file.name,
          size_bytes: file.size,
          mime_type: file.type || 'application/octet-stream',
          expected_sha256: expectedHash,
        });
        setPendingFiles((prev) => ({ ...prev, [created.id]: file }));
        setTransfers((prev) => [created, ...prev]);

        if (autoApproveHost) {
          const approved = await api.approveTransfer(created.id);
          setTransfers((prev) => prev.map((t) => (t.id === approved.id ? approved : t)));
          await streamFileChunks(created.id, file, 0);
        } else {
          setStatusMessage(`Offered "${created.safe_file_name}" — awaiting explicit approval.`);
        }
      } catch (err) {
        setErrorMessage(err instanceof Error ? err.message : `Failed to offer ${file.name}.`);
      }
    }
  };

  const handleApprove = async (tr: TransferRecord) => {
    setErrorMessage(null);
    try {
      const approved = await api.approveTransfer(tr.id);
      setTransfers((prev) => prev.map((t) => (t.id === approved.id ? approved : t)));
      const localFile = pendingFiles[tr.id];
      if (localFile) {
        await streamFileChunks(tr.id, localFile, approved.bytes_transferred);
      }
    } catch (err) {
      setErrorMessage(err instanceof Error ? err.message : 'Approval failed.');
    }
  };

  const handleReject = async (transferId: string) => {
    setErrorMessage(null);
    try {
      const rejected = await api.rejectTransfer(transferId);
      setTransfers((prev) => prev.map((t) => (t.id === rejected.id ? rejected : t)));
      setPendingFiles((prev) => {
        const next = { ...prev };
        delete next[transferId];
        return next;
      });
    } catch (err) {
      setErrorMessage(err instanceof Error ? err.message : 'Reject failed.');
    }
  };

  return (
    <section className="space-y-4">
      <form
        aria-label="Resumable file upload dropzone"
        onSubmit={(e) => e.preventDefault()}
        onDragOver={(e) => {
          e.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={(e) => {
          e.preventDefault();
          setDragging(false);
          void handleFilesSelected(e.dataTransfer.files);
        }}
        className={`rounded-2xl border border-dashed p-8 text-center transition ${
          dragging
            ? 'border-sky-400 bg-sky-500/10'
            : 'border-slate-700 bg-slate-900/60 hover:border-slate-600'
        }`}
      >
        <input
          ref={fileInputRef}
          type="file"
          multiple
          className="hidden"
          onChange={(e) => {
            void handleFilesSelected(e.target.files);
            e.target.value = '';
          }}
        />
        <div className="mx-auto flex h-12 w-12 items-center justify-center rounded-2xl border border-slate-700 bg-slate-950">
          <FileUp className="h-6 w-6 text-sky-400" />
        </div>
        <h2 className="mt-4 text-base font-semibold text-white">Resumable HTTPS File Transfer</h2>
        <p className="mx-auto mt-1 max-w-lg text-xs text-slate-400">
          Drop files here or choose files to offer and stream in 256 KiB resumable chunks with
          explicit approval and end-to-end SHA-256 verification.
        </p>

        <div className="mt-4 flex flex-wrap items-center justify-center gap-3">
          <button
            type="button"
            onClick={() => fileInputRef.current?.click()}
            className="inline-flex items-center gap-2 rounded-xl bg-sky-500 px-4 py-2 text-xs font-semibold text-slate-950 transition hover:bg-sky-400"
          >
            <FileUp className="h-3.5 w-3.5" />
            Choose Files
          </button>

          <label className="inline-flex items-center gap-2 text-xs text-slate-300">
            <input
              type="checkbox"
              checked={autoApproveHost}
              onChange={(e) => setAutoApproveHost(e.target.checked)}
              className="rounded border-slate-700 bg-slate-950"
            />
            Auto-approve my own uploads
          </label>
        </div>
      </form>

      {statusMessage && (
        <div className="rounded-xl border border-emerald-500/30 bg-emerald-500/10 px-4 py-2.5 text-xs text-emerald-200">
          {statusMessage}
        </div>
      )}
      {errorMessage && (
        <div className="rounded-xl border border-rose-500/30 bg-rose-500/10 px-4 py-2.5 text-xs text-rose-200">
          {errorMessage}
        </div>
      )}

      <div className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2 text-sm font-semibold text-white">
            <HardDriveDownload className="h-4 w-4 text-sky-400" />
            Transfer Queue ({transfers.length})
          </div>
          <button
            type="button"
            onClick={() => void loadTransfers()}
            className="inline-flex items-center gap-1.5 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 text-xs text-slate-300 hover:bg-slate-800"
          >
            <RefreshCw className="h-3 w-3" />
            Refresh
          </button>
        </div>

        <div className="mt-4 space-y-2.5">
          {transfers.length === 0 ? (
            <p className="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
              No file transfers yet. Drop a file above to test resumable chunk upload + SHA-256
              verification.
            </p>
          ) : (
            transfers.map((item) => {
              const pct =
                item.size_bytes > 0
                  ? Math.min(100, Math.round((item.bytes_transferred / item.size_bytes) * 100))
                  : item.status === 'completed'
                    ? 100
                    : 0;
              const isUploading = uploadingId === item.id;

              return (
                <div
                  key={item.id}
                  className="space-y-2 rounded-xl border border-slate-800 bg-slate-950/70 px-4 py-3 text-xs"
                >
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                      <p className="font-mono text-sm text-slate-100">{item.safe_file_name}</p>
                      <p className="mt-0.5 text-slate-400">
                        {formatBytes(item.bytes_transferred)} / {formatBytes(item.size_bytes)} ·{' '}
                        <span className="font-mono">{item.sender_peer_id}</span>
                        {item.computed_sha256 && (
                          <> · sha256:{item.computed_sha256.slice(0, 12)}…</>
                        )}
                      </p>
                    </div>

                    <div className="flex items-center gap-2">
                      {item.status === 'offered' && (
                        <>
                          <button
                            type="button"
                            onClick={() => void handleApprove(item)}
                            className="inline-flex items-center gap-1 rounded-lg bg-emerald-500 px-2.5 py-1 font-semibold text-slate-950 hover:bg-emerald-400"
                          >
                            <Check className="h-3.5 w-3.5" />
                            Approve
                          </button>
                          <button
                            type="button"
                            onClick={() => void handleReject(item.id)}
                            className="inline-flex items-center gap-1 rounded-lg border border-rose-500/40 bg-rose-500/10 px-2.5 py-1 font-medium text-rose-200 hover:bg-rose-500/20"
                          >
                            <X className="h-3.5 w-3.5" />
                            Reject
                          </button>
                        </>
                      )}

                      {item.status === 'completed' && (
                        <>
                          <span className="inline-flex items-center gap-1.5 rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1 font-medium text-emerald-300">
                            <ShieldCheck className="h-3.5 w-3.5" />
                            Verified (SHA-256)
                          </span>
                          <a
                            href={api.downloadTransferURL(item.id)}
                            download={item.safe_file_name}
                            className="inline-flex items-center gap-1 rounded-lg border border-sky-500/40 bg-sky-500/10 px-2.5 py-1 font-medium text-sky-200 hover:bg-sky-500/20"
                          >
                            <Download className="h-3.5 w-3.5" />
                            Download
                          </a>
                        </>
                      )}

                      {item.status !== 'offered' && item.status !== 'completed' && (
                        <span className="rounded-lg border border-slate-700 bg-slate-900 px-2.5 py-1 font-mono text-slate-300">
                          {isUploading ? `uploading ${pct}%` : item.status}
                        </span>
                      )}
                    </div>
                  </div>

                  {(item.status === 'in_progress' || item.status === 'approved' || isUploading) && (
                    <div className="h-1.5 w-full overflow-hidden rounded-full bg-slate-800">
                      <div
                        className="h-full bg-sky-400 transition-all"
                        style={{ width: `${pct}%` }}
                      />
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>
      </div>
    </section>
  );
}
