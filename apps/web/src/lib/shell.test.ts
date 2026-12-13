import { describe, expect, test } from 'bun:test';
import { detectShell, isBrowserShortcut, type ShellProbe, stripShellParam } from './shell';

const CHROME_LINUX =
  'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36';
const EDGE_WINDOWS =
  'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 Edg/140.0.0.0';
const SAFARI_MAC =
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.0 Safari/605.1.15';
const WKWEBVIEW_MAC =
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko)';

function probe(over: Partial<ShellProbe>): ShellProbe {
  return {
    search: '',
    loopback: true,
    userAgent: CHROME_LINUX,
    standalone: false,
    stored: null,
    ...over,
  };
}

describe('detectShell', () => {
  test('a guest browser is never a shell, whatever the URL says', () => {
    expect(detectShell(probe({ loopback: false, search: '?shell=linux' }))).toBeNull();
    expect(detectShell(probe({ loopback: false, standalone: true }))).toBeNull();
    expect(detectShell(probe({ loopback: false, stored: 'mac' }))).toBeNull();
    expect(detectShell(probe({ loopback: false, userAgent: WKWEBVIEW_MAC }))).toBeNull();
  });

  test('the local dashboard in an ordinary browser tab is not a shell', () => {
    expect(detectShell(probe({}))).toBeNull();
    expect(detectShell(probe({ userAgent: SAFARI_MAC }))).toBeNull();
    expect(detectShell(probe({ userAgent: EDGE_WINDOWS }))).toBeNull();
  });

  test('the parameter the shells add wins', () => {
    expect(detectShell(probe({ search: '?shell=linux' }))).toBe('linux');
    expect(detectShell(probe({ search: '?viewer=abc&shell=Windows' }))).toBe('windows');
    expect(detectShell(probe({ search: '?shell=mac', stored: 'linux' }))).toBe('mac');
  });

  test('an unknown value is ignored', () => {
    expect(detectShell(probe({ search: '?shell=1' }))).toBeNull();
    expect(detectShell(probe({ stored: 'yes' }))).toBeNull();
  });

  test('the kind is remembered for the window after the parameter is stripped', () => {
    expect(detectShell(probe({ stored: 'windows' }))).toBe('windows');
  });

  test('the Mac app web view is recognised without a parameter', () => {
    expect(detectShell(probe({ userAgent: WKWEBVIEW_MAC }))).toBe('mac');
  });

  test('a chromeless app window is recognised by platform', () => {
    expect(detectShell(probe({ standalone: true }))).toBe('linux');
    expect(detectShell(probe({ standalone: true, userAgent: EDGE_WINDOWS }))).toBe('windows');
  });
});

describe('stripShellParam', () => {
  test('removes only the shell parameter', () => {
    expect(stripShellParam('http://127.0.0.1:7443/?shell=linux')).toBe('/');
    expect(stripShellParam('http://127.0.0.1:7443/?viewer=abc&shell=linux#x')).toBe(
      '/?viewer=abc#x',
    );
  });
});

describe('isBrowserShortcut', () => {
  const key = (
    k: string,
    mods: Partial<Record<'ctrl' | 'meta' | 'shift' | 'alt', boolean>> = {},
  ) => ({
    key: k,
    ctrlKey: !!mods.ctrl,
    metaKey: !!mods.meta,
    shiftKey: !!mods.shift,
    altKey: !!mods.alt,
  });

  test('blocks reload, print, save, source, find and developer tools', () => {
    for (const k of ['r', 'p', 's', 'u', 'f', 'R']) {
      expect(isBrowserShortcut(key(k, { ctrl: true }), 'linux')).toBe(true);
    }
    expect(isBrowserShortcut(key('F5'), 'windows')).toBe(true);
    expect(isBrowserShortcut(key('F12'), 'windows')).toBe(true);
    expect(isBrowserShortcut(key('I', { ctrl: true, shift: true }), 'linux')).toBe(true);
    expect(isBrowserShortcut(key('r', { meta: true }), 'mac')).toBe(true);
    expect(isBrowserShortcut(key('i', { meta: true, alt: true }), 'mac')).toBe(true);
  });

  test('leaves clipboard, undo, select-all and zoom alone', () => {
    for (const k of ['c', 'v', 'x', 'a', 'z', '=', '-', '0']) {
      expect(isBrowserShortcut(key(k, { ctrl: true }), 'linux')).toBe(false);
      expect(isBrowserShortcut(key(k, { meta: true }), 'mac')).toBe(false);
    }
    expect(isBrowserShortcut(key('Z', { ctrl: true, shift: true }), 'linux')).toBe(false);
  });

  test('uses the platform modifier', () => {
    expect(isBrowserShortcut(key('r', { ctrl: true }), 'mac')).toBe(false);
    expect(isBrowserShortcut(key('r', { meta: true }), 'linux')).toBe(false);
    expect(isBrowserShortcut(key('r'), 'linux')).toBe(false);
  });
});
