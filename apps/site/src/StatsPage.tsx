import { type ReactNode, useCallback, useEffect, useRef, useState } from 'react';
import { collectorSourceUrl, privacyDocsUrl, statsFeedUrl, statsOrigin } from './config';
import { releasesUrl } from './downloads';
import { Footer } from './Footer';
import { Header } from './Hero';
import {
  formatCount,
  formatPercent,
  formatUpdated,
  parseStats,
  type Slice,
  type StatsView,
  share,
} from './stats';

type Load = { state: 'loading' } | { state: 'error' } | { state: 'ready'; stats: StatsView };

function useStats(): [Load, () => void] {
  const [load, setLoad] = useState<Load>({ state: 'loading' });
  const stop = useRef<() => void>(undefined);
  const start = useCallback(() => {
    let active = true;
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), 10000);
    setLoad({ state: 'loading' });
    fetch(statsFeedUrl, { signal: controller.signal, credentials: 'omit' })
      .then((response) => {
        if (!response.ok) throw new Error(String(response.status));
        return response.json();
      })
      .then((json) => {
        const stats = parseStats(json);
        if (active) setLoad(stats ? { state: 'ready', stats } : { state: 'error' });
      })
      .catch(() => {
        if (active) setLoad({ state: 'error' });
      })
      .finally(() => clearTimeout(timer));
    return () => {
      active = false;
      clearTimeout(timer);
      controller.abort();
    };
  }, []);
  useEffect(() => {
    stop.current = start();
    return () => stop.current?.();
  }, [start]);
  const retry = useCallback(() => {
    stop.current?.();
    stop.current = start();
  }, [start]);
  return [load, retry];
}

function Metric({
  label,
  load,
  value,
  empty,
  note,
}: {
  label: string;
  load: Load;
  value: string | null;
  empty: string;
  note?: string;
}) {
  let body: ReactNode;
  if (load.state === 'loading') body = <span className="pending">Loading…</span>;
  else if (load.state === 'error') body = <span className="empty">Unavailable</span>;
  else if (value === null) body = <span className="empty">{empty}</span>;
  else body = value;
  return (
    <div className="metric">
      <dt>{label}</dt>
      <dd>{body}</dd>
      {note && <p>{note}</p>}
    </div>
  );
}

function Breakdown({ title, slices }: { title: string; slices: Slice[] }) {
  const total = slices.reduce((sum, slice) => sum + slice.value, 0);
  if (total === 0) return null;
  return (
    <div className="breakdown">
      <h3>{title}</h3>
      <ul>
        {slices.map(({ label, value }) => (
          <li key={label}>
            <span className="slice-label">{label}</span>
            <span className="slice-value">
              {formatCount(value)}
              <small> · {formatPercent(share(value, total))}</small>
            </span>
            <span className="bar" aria-hidden="true">
              <span style={{ width: `${share(value, total)}%` }} />
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}

function Updated({ load }: { load: Load }) {
  if (load.state === 'loading') return <>Loading the latest numbers…</>;
  if (load.state === 'error') return <>Last updated: unavailable</>;
  const label = load.stats.updated ? formatUpdated(load.stats.updated) : null;
  if (!label || !load.stats.updated) return <>Last updated: unknown</>;
  return (
    <>
      Last updated <time dateTime={load.stats.updated}>{label}</time>
    </>
  );
}

function count(value: number | null | undefined) {
  if (value === null || value === undefined) return null;
  return value === 0 ? null : formatCount(value);
}

export function StatsPage({
  releaseUrl,
  downloadVersion,
}: {
  releaseUrl?: string;
  downloadVersion?: string;
}) {
  const [load, retry] = useStats();
  const stats = load.state === 'ready' ? load.stats : null;
  const downloads = stats?.downloads ?? null;
  const installs = stats?.installs ?? null;
  const sessions = stats?.sessions ?? null;
  return (
    <>
      <a className="skip" href="#stats-main">
        Skip to the numbers
      </a>
      <Header
        releaseUrl={releaseUrl || releasesUrl}
        downloads={Boolean(downloadVersion)}
        page="stats"
      />
      <main id="stats-main" tabIndex={-1}>
        <section className="stats-intro" id="home" aria-labelledby="stats-heading">
          <div className="wrap">
            <h1 id="stats-heading">TailConnect in numbers</h1>
            <p>
              Live figures from the same open collector the app reports to. Nothing here is
              estimated, rounded up or typed in by hand. When a number is zero, or the feed can’t be
              reached, this page says so.
            </p>
            <p className="updated" role="status">
              <Updated load={load} />
            </p>
            {load.state === 'error' && (
              <div className="notice">
                <p>
                  The live numbers couldn’t be loaded from <code>{new URL(statsOrigin).host}</code>.
                  No figures are shown until they can be.
                </p>
                <button type="button" className="action secondary" onClick={retry}>
                  Try again
                </button>
              </div>
            )}
          </div>
        </section>

        <section className="wrap stats-section" aria-labelledby="downloads-heading">
          <h2 id="downloads-heading">Downloads</h2>
          <dl className="metrics">
            <Metric
              label="Total downloads"
              load={load}
              value={count(downloads?.total)}
              empty={downloads ? 'None yet' : 'Not reported'}
              note="Installers and archives across every published release. Checksums, signatures and update checks are not counted."
            />
            {downloads?.last30d !== null && downloads?.last30d !== undefined && (
              <Metric
                label="Downloads, last 30 days"
                load={load}
                value={count(downloads.last30d)}
                empty="None yet"
              />
            )}
            <Metric
              label="Latest release"
              load={load}
              value={stats?.latestRelease ?? null}
              empty="Not reported"
            />
            <Metric
              label="GitHub stars"
              load={load}
              value={count(stats?.stars)}
              empty={stats?.stars === 0 ? 'None yet' : 'Not reported'}
            />
          </dl>
          {downloads && (
            <div className="breakdowns">
              <Breakdown title="By operating system" slices={downloads.byOs} />
              <Breakdown title="By format" slices={downloads.byFormat} />
            </div>
          )}
        </section>

        <section className="wrap stats-section" aria-labelledby="installs-heading">
          <h2 id="installs-heading">Active installs</h2>
          <dl className="metrics">
            <Metric
              label="Active installs, last 30 days"
              load={load}
              value={count(installs?.active)}
              empty={installs ? 'None reported yet' : 'Not reported'}
              note="Anonymous install ids that reported in the last 30 days. People who turn reporting off aren’t counted, so the real number is higher."
            />
          </dl>
          {installs && (
            <div className="breakdowns">
              <Breakdown title="By operating system" slices={installs.byOs} />
              <Breakdown title="Version adoption" slices={installs.versions} />
            </div>
          )}
        </section>

        <section className="wrap stats-section" aria-labelledby="sessions-heading">
          <h2 id="sessions-heading">Sessions and reliability</h2>
          <dl className="metrics">
            <Metric
              label="Sessions, last 30 days"
              load={load}
              value={count(sessions?.last30d)}
              empty={sessions ? 'None reported yet' : 'Not reported'}
              note="Remote desktop, guest support and meeting sessions that ended and were reported."
            />
            <Metric
              label="Direct peer-to-peer"
              load={load}
              value={sessions?.directPct != null ? formatPercent(sessions.directPct) : null}
              empty={sessions ? 'No sessions yet' : 'Not reported'}
              note="Share of sessions in the last 30 days that connected straight between the two computers, with no relay."
            />
            {stats?.crashFreePct != null && (
              <Metric
                label="Crash-free installs"
                load={load}
                value={formatPercent(stats.crashFreePct)}
                empty="Not reported"
                note="Active installs with no crash report in the last 30 days."
              />
            )}
          </dl>
        </section>

        <section className="wrap stats-section how-we-count" aria-labelledby="count-heading">
          <h2 id="count-heading">How we count</h2>
          <ul>
            <li>No cookies. This page and the app never set one.</li>
            <li>No IP address is stored. Requests are counted, then the address is discarded.</li>
            <li>
              The app’s install id is a hash that rotates every month, so it can’t be followed from
              one month to the next or tied to a person.
            </li>
            <li>
              Website visits and download clicks are counted per day, with no user agent and no
              identifier. Browsers sending Do Not Track or Global Privacy Control are skipped.
            </li>
            <li>
              Download totals come from GitHub’s own release counters, so they include automated
              fetches.
            </li>
          </ul>
          <h3>Turn it off</h3>
          <p>
            In the app, switch off <strong>Anonymous usage statistics</strong> under Settings →
            People and privacy. To switch it off for a single run, set <code>DO_NOT_TRACK=1</code>{' '}
            or <code>TAILCONNECT_NO_TELEMETRY=1</code>, or start with <code>--no-telemetry</code>.
          </p>
          <p className="read-more">
            <a href={collectorSourceUrl}>Collector source code</a>
            <a href={privacyDocsUrl}>Privacy and usage reports</a>
          </p>
        </section>
      </main>
      <Footer page="stats" />
    </>
  );
}
