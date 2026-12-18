import {
  ArrowDown,
  ArrowUpRight,
  Download,
  Laptop,
  Menu,
  Monitor,
  MousePointer2,
  MoveHorizontal,
  X,
} from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { BrandLogo } from '../../web/src/components/BrandLogo';
import { RepoStats } from './RepoStats';

export type Computer = 'Home PC' | 'Work Mac';
type LaunchDemo = (computer: Computer) => void;

export function Brand({ href = '#home' }: { href?: string }) {
  return (
    <a href={href} className="brand" aria-label="TailConnect home">
      <BrandLogo size={42} decorative />
      TailConnect
    </a>
  );
}

const sections = [
  ['how-it-works', 'How it works'],
  ['features', 'Features'],
  ['compare', 'Compare'],
  ['faq', 'FAQ'],
];

export function Header({
  releaseUrl,
  downloads,
  page = 'home',
}: {
  releaseUrl: string;
  downloads?: boolean;
  page?: 'home' | 'stats';
}) {
  const base = page === 'home' ? '' : '/';
  const [scrolled, setScrolled] = useState(false);
  const [open, setOpen] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  const header = useRef<HTMLElement>(null);
  const [active, setActive] = useState('');
  useEffect(() => {
    const targets = sections.map(([id]) => document.getElementById(id));
    function update() {
      setScrolled(window.scrollY > 30);
      const line = window.innerHeight * 0.36;
      setActive(
        targets.find((section) => {
          const bounds = section?.getBoundingClientRect();
          return bounds && bounds.top <= line && bounds.bottom > line;
        })?.id ?? '',
      );
    }
    update();
    window.addEventListener('scroll', update, { passive: true });
    window.addEventListener('resize', update);
    return () => {
      window.removeEventListener('scroll', update);
      window.removeEventListener('resize', update);
    };
  }, []);
  useEffect(() => {
    if (!open) return;
    function outside(event: Event) {
      if (!header.current?.contains(event.target as Node)) setOpen(false);
    }
    function navigate(event: MouseEvent) {
      if (event.target instanceof Element && event.target.closest('a')) setOpen(false);
    }
    function dismiss(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        setOpen(false);
        toggle.current?.focus();
      }
    }
    document.addEventListener('click', navigate);
    document.addEventListener('pointerdown', outside);
    document.addEventListener('focusin', outside);
    document.addEventListener('keydown', dismiss);
    return () => {
      document.removeEventListener('click', navigate);
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('focusin', outside);
      document.removeEventListener('keydown', dismiss);
    };
  }, [open]);

  return (
    <header
      className={`site-header ${open ? 'open' : ''} ${scrolled ? 'scrolled' : ''}`}
      ref={header}
    >
      <div className="header-inner">
        <Brand href={page === 'home' ? '#home' : '/'} />
        <a className="action get-app" href={downloads ? `${base}#get` : releaseUrl}>
          {downloads ? (
            <>
              Download <Download size={18} />
            </>
          ) : (
            <>
              Get TailConnect <ArrowUpRight size={19} />
            </>
          )}
        </a>
        <button
          type="button"
          className="toggle-menu"
          aria-controls="nav"
          aria-label={open ? 'Close navigation' : 'Open navigation'}
          aria-expanded={open}
          onClick={() => setOpen(!open)}
          ref={toggle}
        >
          {open ? <X /> : <Menu />}
        </button>
        <nav aria-label="Main" id="nav">
          {sections.map(([id, label]) => (
            <a
              href={`${base}#${id}`}
              key={id}
              aria-current={active === id ? 'location' : undefined}
            >
              {label}
            </a>
          ))}
          <a href="/docs">Docs</a>
          <a href="/stats" aria-current={page === 'stats' ? 'page' : undefined}>
            Stats
          </a>
          <RepoStats />
        </nav>
      </div>
    </header>
  );
}

function useValleyMotion() {
  const hero = useRef<HTMLElement>(null);
  useEffect(() => {
    const el = hero.current;
    if (!el) return;
    const motion = window.matchMedia('(prefers-reduced-motion: reduce)');
    const sky = el.querySelector<HTMLElement>('.valley');
    const pulse = el.querySelector<HTMLElement>('.packet');
    if (!sky || !pulse) return;
    let frame = 0;
    let position = 0.5;
    let target = 0.5;
    let x = 0;
    let y = 0;
    let scroll = 0;
    const paint = () => {
      frame = 0;
      position += (target - position) * 0.12;
      const lift = 4 * position * (1 - position);
      pulse.style.left = `${position * 100}%`;
      pulse.style.top = `${100 - lift * 100}%`;
      sky.style.setProperty('--pan', `${x * -8}px`);
      sky.style.setProperty('--tilt', `${y * -5 + scroll * 0.12}px`);
      sky.style.setProperty('--glide', `${scroll * 0.16 + x * 26}px`);
      sky.style.setProperty('--rise', `${scroll * -0.12 + y * 18}px`);
      if (Math.abs(target - position) > 0.001) frame = requestAnimationFrame(paint);
    };
    function schedule() {
      if (!frame) frame = requestAnimationFrame(paint);
    }
    function move(event: PointerEvent) {
      if (motion.matches || event.pointerType === 'touch') return;
      const box = el?.getBoundingClientRect();
      if (!box) return;
      x = event.clientX / box.width - 0.5;
      y = (event.clientY - box.top) / box.height - 0.5;
      target = Math.max(0, Math.min(1, 0.5 + x / 0.55));
      schedule();
    }
    function reset() {
      x = 0;
      y = 0;
      target = 0.5;
      if (motion.matches) {
        position = 0.5;
        scroll = 0;
      }
      schedule();
    }
    function shift() {
      if (motion.matches || window.scrollY > (el?.offsetHeight ?? 0)) return;
      scroll = window.scrollY;
      target = 0.5 + 0.48 * Math.sin(scroll / 120);
      schedule();
    }
    el.addEventListener('pointermove', move);
    el.addEventListener('pointerleave', reset);
    window.addEventListener('scroll', shift, { passive: true });
    motion.addEventListener('change', reset);
    return () => {
      cancelAnimationFrame(frame);
      el.removeEventListener('pointermove', move);
      el.removeEventListener('pointerleave', reset);
      window.removeEventListener('scroll', shift);
      motion.removeEventListener('change', reset);
    };
  }, []);
  return hero;
}

function Flock() {
  return (
    <svg viewBox="0 0 118 72" fill="currentColor" aria-hidden="true">
      <path d="M3 5Q22 4 27 18Q37 14 47 20Q34 18 25 23Q19 12 3 5Z" />
      <path d="M53 34Q68 30 78 43Q87 39 97 43Q85 43 77 48Q69 36 53 34Z" />
      <path d="M86 61Q97 57 103 65Q109 59 118 61Q109 63 104 70Q99 63 86 61Z" />
    </svg>
  );
}

export function Hero({ launch }: { launch: LaunchDemo }) {
  const ref = useValleyMotion();
  return (
    <section className="hero" id="home" ref={ref} aria-labelledby="headline">
      <div className="intro">
        <h1 id="headline">
          Your desktop, <span>anywhere.</span>
        </h1>
        <p>
          Access your computers, help someone remotely,
          <br className="wide-break" /> or meet face to face. One private, peer-to-peer app.
        </p>
        <div className="hero-actions">
          <button type="button" className="action primary" onClick={() => launch('Home PC')}>
            <MousePointer2 className="pointer" />
            Try interactive demo
          </button>
          <a className="action secondary" href="#features">
            Explore features <ArrowDown size={20} />
          </a>
        </div>
      </div>
      <div className="valley">
        <picture>
          <source media="(max-width: 700px)" srcSet="/alpine-mobile.webp" />
          <img alt="" src="/alpine.webp" fetchPriority="high" />
        </picture>
        <span className="birds">
          <Flock />
        </span>
        <span className="birds far">
          <Flock />
        </span>
        <div className="route">
          <svg aria-hidden="true" viewBox="0 0 1000 100" preserveAspectRatio="none">
            <path d="M0 100 Q500 -100 1000 100" vectorEffect="non-scaling-stroke" />
          </svg>
          <span className="packet" />
          <button
            type="button"
            className="connection"
            aria-label="Try a connection between Home PC and Work Mac"
            onClick={() => launch('Home PC')}
          >
            <MoveHorizontal />
          </button>
        </div>
        {(['Home PC', 'Work Mac'] as const).map((name, index) => {
          const Icon = index === 0 ? Monitor : Laptop;
          return (
            <button
              type="button"
              key={name}
              className={index === 0 ? 'host home-pc' : 'host work-mac'}
              aria-label={`Try the ${name} demo`}
              onClick={() => launch(name)}
            >
              <Icon />
              {name}
              <span />
            </button>
          );
        })}
      </div>
    </section>
  );
}
