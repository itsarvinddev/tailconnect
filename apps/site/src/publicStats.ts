import { useEffect, useState } from 'react';
import { statsFeedUrl } from './config';

export interface PublicCounts {
  stars: number;
  forks: number;
  downloads: number;
  sessions: number;
}

type Json = Record<string, unknown>;

function record(value: unknown): Json {
  return value && typeof value === 'object' && !Array.isArray(value) ? (value as Json) : {};
}

function count(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
}

export function parsePublicCounts(json: unknown): PublicCounts | null {
  if (!json || typeof json !== 'object' || Array.isArray(json)) return null;
  const feed = record(json);
  const github = record(feed.github);
  return {
    stars: count(github.stars),
    forks: count(github.forks),
    downloads: count(record(feed.downloads).total),
    sessions: count(record(feed.sessions).total),
  };
}

let pending: Promise<PublicCounts | null> | undefined;

function loadPublicCounts(): Promise<PublicCounts | null> {
  pending ??= fetch(statsFeedUrl, { credentials: 'omit' })
    .then((response) => (response.ok ? response.json() : null))
    .then(parsePublicCounts)
    .catch(() => null);
  return pending;
}

export function usePublicCounts(): PublicCounts | null {
  const [counts, setCounts] = useState<PublicCounts | null>(null);
  useEffect(() => {
    let active = true;
    loadPublicCounts().then((loaded) => {
      if (active) setCounts(loaded);
    });
    return () => {
      active = false;
    };
  }, []);
  return counts;
}

const numberFormat = new Intl.NumberFormat('en-US');

export function formatPublicCount(value: number): string {
  return numberFormat.format(value);
}
