import {
  AppWindow,
  ArrowUp,
  ArrowUpRight,
  ChevronDown,
  Download,
  Laptop,
  MousePointer2,
  ScreenShare,
  TerminalSquare,
  Video,
} from 'lucide-react';
import { useState } from 'react';
import { Comparison } from './Comparison';
import { archives, filename, platforms } from './downloads';
import { Features, Questions } from './Features';
import { Brand, type Computer, Header, Hero } from './Hero';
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

function Downloads({
  version,
  sourceUrl,
  signedChecksums,
}: {
  version: string;
  sourceUrl?: string;
  signedChecksums?: boolean;
}) {
  const href = (suffix: string) => `/downloads/${filename(version, suffix)}`;
  if (sourceUrl) {
    const url = new URL(sourceUrl);
    if (url.protocol !== 'https:' || url.username || url.password)
      throw new Error('VITE_TAILASSIST_SOURCE_URL must be an HTTPS URL without credentials.');
  }
  return (
    <>
      <h2 id="get-heading">Download TailConnect</h2>
      <p>
        Version {version}
        {sourceUrl && (
          <>
            {' · '}
            <a href={sourceUrl} className="release-source">
              Source code
            </a>
          </>
        )}
        <br />
        Install on your computer. Guests can join from a browser.
      </p>
      <div className="downloads">
        {platforms.map(({ name, details, files }) => {
          const Icon = name === 'macOS' ? Laptop : name === 'Windows' ? AppWindow : TerminalSquare;
          return (
            <section key={name} aria-label={name}>
              <h3>
                <Icon size={26} aria-hidden />
                {name}
              </h3>
              <span>{details}</span>
              {files.map(([suffix, arch, format]) => (
                <a
                  key={suffix}
                  className="action"
                  download
                  href={href(suffix)}
                  aria-label={`Download TailConnect for ${name}, ${arch} ${format}`}
                >
                  <Download size={18} aria-hidden />
                  {arch}
                  <small>{format}</small>
                </a>
              ))}
            </section>
          );
        })}
      </div>
      <details className="portable">
        <summary>
          Portable versions and checksums <ChevronDown className="chevron" aria-hidden size={18} />
        </summary>
        <div>
          {archives.map(([suffix, label]) => (
            <a key={suffix} download href={href(suffix)}>
              {label} {suffix.endsWith('.zip') ? '(ZIP)' : '(tar.gz)'}
            </a>
          ))}
          <a href="/downloads/SHA256SUMS.txt" download>
            SHA-256 checksums
          </a>
          {signedChecksums && (
            <>
              <a href="/downloads/SHA256SUMS.txt.asc" download>
                Checksum signature
              </a>
              <a href="/downloads/tailconnect-release.asc" download>
                Yuktiv OpenPGP public key
              </a>
            </>
          )}
        </div>
      </details>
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
            <h2 id="get-heading">
              {releaseUrl ? 'Get TailConnect' : 'TailConnect is in private preview.'}
            </h2>
            <p>
              {releaseUrl
                ? 'Run TailConnect on macOS, Windows or Linux. Guests can join in a browser.'
                : 'Public downloads aren’t available yet. If someone has invited you to a session, open their link in your browser to join.'}
            </p>
            {releaseUrl ? (
              <a href={releaseUrl} className="action secondary">
                Get TailConnect <ArrowUpRight size={20} />
              </a>
            ) : (
              <button type="button" className="action secondary" onClick={onDemo}>
                <MousePointer2 size={20} />
                Try interactive demo
              </button>
            )}
          </>
        )}
      </section>
      <footer className="wrap">
        <Brand />
        <a className="footer-guide" href="/docs">
          Documentation
        </a>
        <a className="back-top" href="#home">
          Back to top <ArrowUp size={17} />
        </a>
      </footer>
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
      <Header releaseUrl={releaseUrl} downloads={Boolean(downloadVersion)} />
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
