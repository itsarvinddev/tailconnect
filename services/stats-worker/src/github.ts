import { classifyReleaseAsset } from './assets';
import { formatUTCDay, upsertGitHubSnapshot, upsertReleaseAssets } from './db';
import type { GitHubSnapshot, ReleaseAssetCount, WorkerEnv } from './types';

interface GitHubRepoAPIResponse {
  stargazers_count?: number;
  forks_count?: number;
}

interface GitHubReleaseAsset {
  name?: string;
  download_count?: number;
}

interface GitHubReleaseAPIResponse {
  tag_name?: string;
  draft?: boolean;
  prerelease?: boolean;
  published_at?: string | null;
  created_at?: string;
  assets?: GitHubReleaseAsset[];
}

export type FetchLike = (input: string | URL | Request, init?: RequestInit) => Promise<Response>;

const MAX_RELEASE_PAGES = 20;

export async function syncGitHubStats(
  env: WorkerEnv,
  fetchImpl: FetchLike = fetch,
  now = new Date(),
): Promise<GitHubSnapshot> {
  const repo = (env.GITHUB_REPO || 'itsarvinddev/tailconnect').trim();
  const headers: Record<string, string> = {
    Accept: 'application/vnd.github+json',
    'User-Agent': 'tailassist-stats-worker/1.0',
    'X-GitHub-Api-Version': '2022-11-28',
  };
  if (env.GITHUB_TOKEN?.trim()) {
    headers.Authorization = `Bearer ${env.GITHUB_TOKEN.trim()}`;
  }

  const repoRes = await fetchImpl(`https://api.github.com/repos/${repo}`, { headers });
  if (!repoRes.ok) {
    throw new Error(`GitHub repo fetch failed: HTTP ${repoRes.status}`);
  }
  const repoData = (await repoRes.json()) as GitHubRepoAPIResponse;

  let latestVersion = '';
  let fallbackVersion = '';
  let totalReleaseDownloads = 0;
  const assets: ReleaseAssetCount[] = [];

  for (let page = 1; page <= MAX_RELEASE_PAGES; page++) {
    const relRes = await fetchImpl(
      `https://api.github.com/repos/${repo}/releases?per_page=100&page=${page}`,
      { headers },
    );
    if (!relRes.ok) {
      throw new Error(`GitHub releases fetch failed (page ${page}): HTTP ${relRes.status}`);
    }
    const releases = (await relRes.json()) as GitHubReleaseAPIResponse[];
    if (!Array.isArray(releases) || releases.length === 0) {
      break;
    }

    for (const rel of releases) {
      if (rel.draft) continue;
      if (!fallbackVersion && rel.tag_name) {
        fallbackVersion = rel.tag_name;
      }
      if (!latestVersion && !rel.prerelease && rel.tag_name) {
        latestVersion = rel.tag_name;
      }
      const published = rel.published_at || rel.created_at || '';
      for (const asset of rel.assets ?? []) {
        if (!rel.tag_name || typeof asset.name !== 'string') continue;
        const downloads =
          typeof asset.download_count === 'number' && asset.download_count > 0
            ? asset.download_count
            : 0;
        assets.push({
          release_tag: rel.tag_name,
          asset: asset.name,
          published_at: published,
          downloads,
        });
        if (classifyReleaseAsset(asset.name)) {
          totalReleaseDownloads += downloads;
        }
      }
    }

    if (releases.length < 100) {
      break;
    }
  }

  const snapshot: GitHubSnapshot = {
    repo,
    stars: Number(repoData.stargazers_count ?? 0),
    forks: Number(repoData.forks_count ?? 0),
    latest_version: latestVersion || fallbackVersion,
    total_release_downloads: totalReleaseDownloads,
    package_downloads: {},
    synced_at: now.toISOString(),
    assets,
  };

  await upsertGitHubSnapshot(env.DB, snapshot);
  await upsertReleaseAssets(env.DB, assets, formatUTCDay(now));
  return snapshot;
}
