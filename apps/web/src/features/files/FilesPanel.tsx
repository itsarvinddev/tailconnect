import { FileUp, HardDriveDownload, ShieldCheck } from 'lucide-react';

const SAMPLE_TRANSFERS = [
  {
    id: 'tr_demo_1',
    name: 'system-diagnostics.tar.gz',
    size: '24.8 MB',
    status: 'Verified (SHA-256)',
    progress: 100,
  },
];

export function FilesPanel() {
  return (
    <section className="space-y-4">
      <div className="rounded-2xl border border-dashed border-slate-700 bg-slate-900/60 p-8 text-center">
        <div className="mx-auto flex h-12 w-12 items-center justify-center rounded-2xl border border-slate-700 bg-slate-950">
          <FileUp className="h-6 w-6 text-sky-400" />
        </div>
        <h2 className="mt-4 text-base font-semibold text-white">Resumable File Transfer</h2>
        <p className="mx-auto mt-1 max-w-lg text-xs text-slate-400">
          Offers negotiate over the <span className="font-mono text-slate-300">files</span>{' '}
          DataChannel and stream over resumable Tailscale HTTPS chunks with end-to-end SHA-256
          verification (<span className="font-mono text-slate-300">internal/files</span>).
        </p>
      </div>

      <div className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-5">
        <div className="flex items-center gap-2 text-sm font-semibold text-white">
          <HardDriveDownload className="h-4 w-4 text-sky-400" />
          Transfer Queue Preview
        </div>

        <div className="mt-4 space-y-2.5">
          {SAMPLE_TRANSFERS.map((item) => (
            <div
              key={item.id}
              className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-800 bg-slate-950/70 px-4 py-3 text-xs"
            >
              <div>
                <p className="font-mono text-sm text-slate-100">{item.name}</p>
                <p className="mt-0.5 text-slate-400">{item.size}</p>
              </div>
              <span className="inline-flex items-center gap-1.5 rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-1 font-medium text-emerald-300">
                <ShieldCheck className="h-3.5 w-3.5" />
                {item.status}
              </span>
            </div>
          ))}
        </div>
      </div>
    </section>
  );
}
