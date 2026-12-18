import { ArrowUp } from 'lucide-react';
import { Brand } from './Hero';
import { RepoStats } from './RepoStats';

export function Footer({ page }: { page: 'home' | 'stats' }) {
  return (
    <footer className="wrap">
      <Brand href={page === 'home' ? '#home' : '/'} />
      <nav className="footer-links" aria-label="Footer">
        <a className="footer-guide" href="/docs">
          Documentation
        </a>
        <a
          className="footer-guide"
          href="/stats"
          aria-current={page === 'stats' ? 'page' : undefined}
        >
          Stats
        </a>
        <a className="footer-guide" href="/docs/reference/code-signing-policy">
          Code signing policy
        </a>
        <RepoStats className="footer-guide" />
      </nav>
      <a className="back-top" href="#home">
        Back to top <ArrowUp size={17} />
      </a>
      <p className="footer-note">
        TailConnect is an independent open-source project. It is not affiliated with Tailscale Inc.
      </p>
    </footer>
  );
}
