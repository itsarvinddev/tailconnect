import { GitFork, Star } from 'lucide-react';
import { repositoryUrl } from './downloads';
import { formatPublicCount, usePublicCounts } from './publicStats';

function plural(value: number, one: string, many: string) {
  return `${formatPublicCount(value)} ${value === 1 ? one : many}`;
}

function GitHubMark() {
  return (
    <svg viewBox="0 0 16 16" width="17" height="17" fill="currentColor" aria-hidden="true">
      <path d="M8 0c4.42 0 8 3.58 8 8a8.013 8.013 0 0 1-5.45 7.59c-.4.08-.55-.17-.55-.38 0-.27.01-1.13.01-2.2 0-.75-.25-1.23-.54-1.48 1.78-.2 3.65-.88 3.65-3.95 0-.88-.31-1.59-.82-2.15.08-.2.36-1.02-.08-2.12 0 0-.67-.22-2.2.82-.64-.18-1.32-.27-2-.27-.68 0-1.36.09-2 .27-1.53-1.03-2.2-.82-2.2-.82-.44 1.1-.16 1.92-.08 2.12-.51.56-.82 1.28-.82 2.15 0 3.06 1.86 3.75 3.64 3.95-.23.2-.44.55-.51 1.07-.46.21-1.61.55-2.33-.66-.15-.24-.6-.83-1.23-.82-.67.01-.27.38.01.53.34.19.73.9.82 1.13.16.45.68 1.31 2.69.94 0 .67.01 1.3.01 1.49 0 .21-.15.45-.55.38A7.995 7.995 0 0 1 0 8c0-4.42 3.58-8 8-8Z" />
    </svg>
  );
}

export function RepoStats({ className = '' }: { className?: string }) {
  const counts = usePublicCounts();
  const stars = counts?.stars ?? 0;
  const forks = counts?.forks ?? 0;
  const label = ['TailConnect on GitHub'];
  if (stars) label.push(plural(stars, 'star', 'stars'));
  if (forks) label.push(plural(forks, 'fork', 'forks'));
  return (
    <a
      className={`repo-stats ${className}`.trim()}
      href={repositoryUrl}
      aria-label={label.join(', ')}
    >
      <GitHubMark />
      {!stars && !forks && <span>GitHub</span>}
      {stars > 0 && (
        <span className="repo-count">
          <Star size={15} aria-hidden />
          {formatPublicCount(stars)}
        </span>
      )}
      {forks > 0 && (
        <span className="repo-count">
          <GitFork size={15} aria-hidden />
          {formatPublicCount(forks)}
        </span>
      )}
    </a>
  );
}

export function UsageCounts() {
  const counts = usePublicCounts();
  const parts: string[] = [];
  if (counts?.downloads) parts.push(plural(counts.downloads, 'download', 'downloads'));
  if (counts?.sessions) parts.push(plural(counts.sessions, 'session', 'sessions'));
  if (!parts.length) return null;
  return <p className="usage-counts">{parts.join(' · ')}</p>;
}
