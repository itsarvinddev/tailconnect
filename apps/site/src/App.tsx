import {
  AppWindow,
  ArrowDown,
  ArrowUpRight,
  Download,
  Laptop,
  MousePointer2,
  ScreenShare,
  TerminalSquare,
  Video,
} from 'lucide-react';
import { useEffect, useState } from 'react';
import { trackDownload } from './beacon';
import { Comparison } from './Comparison';
import {
  detectVisitor,
  filename,
  platforms,
  type Recommendation,
  recommend,
  releaseAsset,
  releasePage,
  releasesUrl,
  sourceArchive,
  type Visitor,
} from './downloads';
import { Features, Questions } from './Features';
import { Footer } from './Footer';
import { type Computer, Header, Hero } from './Hero';
import { UsageCounts } from './RepoStats';
import { Session } from './Session';

const scenarios = {
  remote: {
    title: 'Remote desktop',
    name: 'Desktop',
    icon: Laptop,
    text: 'Choose a computer on your private network. Pick a display and use it from your laptop, tablet or phone.',
    hint: 'Switch displays, sketch with the pen or send a sample file.',
  },
  support: {
    title: 'Guest support',
    name: 'Support',
    icon: ScreenShare,
    text: 'Send a temporary link to someone you trust. They can join from a browser while you decide what they can do.',
    hint: 'Admit Maya, allow control, then take it back.',
  },
  meet: {
    title: 'Video meetings',
    name: 'Meet',
    icon: Video,
    text: 'Start a call for up to six people. Talk face to face, bring everyone to the same screen and draw attention to a detail.',
    hint: 'Pin a person, toggle your mic or share a sample screen.',
  },
};
type Scenario = keyof typeof scenarios;

function Demo({ computer }: { computer: Computer }) {
  const [mode, setMode] = useState<Scenario>('remote');
  const current = scenarios[mode];
  return (
    <>
      <div className="demo-copy">
        <h2 id="demo-heading">Take the controls.</h2>
        <p>This demo runs in your browser. It never accesses your screen, camera or files.</p>
      </div>
      <div className="modes">
        {(Object.keys(scenarios) as Scenario[]).map((key) => {
          const { title, name, icon: Icon, text } = scenarios[key];
          return (
            <div key={key} className="scenario">
              <button
                type="button"
                onClick={() => setMode(key)}
                aria-pressed={key === mode}
                aria-controls="demo-screen"
              >
                <Icon size={23} />
                <span>{title}</span>
                <span className="short-name">{name}</span>
              </button>
              {key === mode && <p>{text}</p>}
            </div>
          );
        })}
      </div>
      <div id="demo-screen">
        <Session mode={mode} computer={computer} key={mode} />
        <p className="hint">
          <MousePointer2 size={18} />
          {current.hint}
        </p>
      </div>
    </>
  );
}

function QuickDownload({ href }: { href: (suffix: string) => string }) {
  const [visitor, setVisitor] = useState<Visitor | null>(null);
  const [started, setStarted] = useState<Recommendation | null>(null);
  useEffect(() => {
    let active = true;
    detectVisitor().then(
      (found) => active && setVisitor(found),
      () => active && setVisitor({ os: 'unknown', arch: 'amd64', archKnown: false }),
    );
    return () => {
      active = false;
    };
  }, []);
  const pick = visitor && recommend(visitor);
  if (!pick) {
    return (
      <div className="quick">
        <a className="action quick-main" href="#all-downloads">
          Choose your download <ArrowDown size={20} aria-hidden />
        </a>
        <p className="quick-note">
          {visitor?.os === 'mobile'
            ? 'TailConnect runs on macOS, Windows and Linux. Open this page on your computer to install it. Guests can join a meeting from this browser.'
            : 'Installers for macOS, Windows and Linux.'}
        </p>
      </div>
    );
  }
  return (
    <div className="quick">
      <a
        className="action quick-main"
        href={href(pick.suffix)}
        onClick={() => {
          setStarted(pick);
          trackDownload(pick.suffix, 'quick');
        }}
        aria-label={`Download TailConnect for ${pick.platform}, ${pick.build}`}
      >
        <Download size={22} aria-hidden />
        Download for {pick.platform}
        <small>{pick.build}</small>
      </a>
      <p className="quick-note" aria-live="polite">
        {started ? (
          <>
            Your download is starting from GitHub. <a href={href(started.suffix)}>Try again</a> if
            it did not begin.
          </>
        ) : (
          pick.alternatives.map(({ prompt, label, suffix }, index) => (
            <span key={suffix}>
              {index > 0 && ' · '}
              {prompt}{' '}
              <a href={href(suffix)} onClick={() => trackDownload(suffix, 'list')}>
                {label}
              </a>
            </span>
          ))
        )}
      </p>
    </div>
  );
}

function Downloads({
  version,
  sourceUrl,
  signedChecksums,
}: {
  version: string;
  sourceUrl?: string;
  signedChecksums?: boolean;
}) {
  const href = (suffix: string) => releaseAsset(version, filename(version, suffix));
  if (sourceUrl) {
    const url = new URL(sourceUrl);
    if (url.protocol !== 'https:' || url.username || url.password)
      throw new Error('VITE_TAILCONNECT_SOURCE_URL must be an HTTPS URL without credentials.');
  }
  const source = sourceUrl || sourceArchive(version);
  return (
    <>
      <h2 id="get-heading">Download TailConnect</h2>
      <UsageCounts />
      <p>
        Version {version}
        {' · '}
        <a href={releasePage(version)} className="release-source">
          Release notes
        </a>
        {' · '}
        <a href={source} className="release-source">
          Source code
        </a>
        <br />
        Install on your computer. Guests can join from a browser.
      </p>
      <QuickDownload href={href} />
      <div className="downloads" id="all-downloads">
        {platforms.map(({ os, name, details, installers, others }) => {
          const Icon = os === 'macos' ? Laptop : os === 'windows' ? AppWindow : TerminalSquare;
          return (
            <section key={os} aria-label={name}>
              <h3>
                <Icon size={26} aria-hidden />
                {name}
              </h3>
              <span>{details}</span>
              {installers.map(({ suffix, label, format }) => (
                <a
                  key={suffix}
                  className="action"
                  href={href(suffix)}
                  aria-label={`Download TailConnect for ${name}, ${label} ${format}`}
                  onClick={() => trackDownload(suffix, 'list')}
                >
                  <Download size={18} aria-hidden />
                  {label}
                  <small>{format}</small>
                </a>
              ))}
              <ul className="other-formats" aria-label={`Other ${name} downloads`}>
                {others.map(([suffix, label]) => (
                  <li key={suffix}>
                    <a href={href(suffix)} onClick={() => trackDownload(suffix, 'list')}>
                      {label}
                    </a>
                  </li>
                ))}
              </ul>
            </section>
          );
        })}
      </div>
      <p className="all-builds">
        {signedChecksums && (
          <>
            <a href={releaseAsset(version, 'SHA256SUMS.txt')}>SHA-256 checksums</a>
            {' · '}
            <a href={releaseAsset(version, 'SHA256SUMS.txt.asc')}>Checksum signature</a>
            {' · '}
            <a href={releaseAsset(version, 'tailconnect-release.asc')}>Yuktiv OpenPGP public key</a>
            <br />
          </>
        )}
        All builds{signedChecksums ? '' : ' and checksums'} are on the{' '}
        <a href={releasePage(version)}>
          GitHub releases page <ArrowUpRight size={15} aria-hidden />
        </a>
        {' · '}
        <a href="/docs/reference/code-signing-policy">Code signing policy</a>
      </p>
    </>
  );
}

interface SiteProps {
  releaseUrl?: string;
  downloadVersion?: string;
  signedChecksums?: boolean;
  sourceUrl?: string;
}

function Closing({
  releaseUrl,
  downloadVersion,
  signedChecksums,
  sourceUrl,
  onDemo,
}: SiteProps & { onDemo: () => void }) {
  return (
    <>
      <section className="closing" id="get" aria-labelledby="get-heading">
        <img loading="lazy" src="/twilight.webp" alt="" />
        {downloadVersion ? (
          <Downloads
            version={downloadVersion}
            sourceUrl={sourceUrl}
            signedChecksums={signedChecksums}
          />
        ) : (
          <>
            <h2 id="get-heading">Get TailConnect</h2>
            <UsageCounts />
            <p>
              Download the latest release for macOS, Windows or Linux from GitHub. TailConnect is
              free and open source. Guests can join from a browser.
            </p>
            <div className="closing-actions">
              <a href={releaseUrl || releasesUrl} className="action secondary">
                Get TailConnect <ArrowUpRight size={20} />
              </a>
              <button type="button" className="action secondary" onClick={onDemo}>
                <MousePointer2 size={20} />
                Try interactive demo
              </button>
            </div>
          </>
        )}
      </section>
      <Footer page="home" />
    </>
  );
}

export function App({ releaseUrl, downloadVersion, sourceUrl, signedChecksums }: SiteProps) {
  const [demo, setDemo] = useState({ computer: 'Home PC' as Computer, visit: 0 });
  function launch(computer: Computer) {
    setDemo((prev) => ({ computer, visit: prev.visit + 1 }));
    const section = document.getElementById('how-it-works');
    section?.focus({ preventScroll: true });
    section?.scrollIntoView();
  }
  return (
    <>
      <a className="skip" href="#how-it-works">
        Skip to interactive demo
      </a>
      <Header releaseUrl={releaseUrl || releasesUrl} downloads={Boolean(downloadVersion)} />
      <main>
        <Hero launch={launch} />
        <section
          id="how-it-works"
          tabIndex={-1}
          className="wrap section demo"
          aria-labelledby="demo-heading"
        >
          <Demo computer={demo.computer} key={demo.visit} />
        </section>
        <Features />
        <Comparison />
        <Questions />
      </main>
      <Closing
        downloadVersion={downloadVersion}
        signedChecksums={signedChecksums}
        releaseUrl={releaseUrl}
        sourceUrl={sourceUrl}
        onDemo={() => launch('Home PC')}
      />
    </>
  );
}
