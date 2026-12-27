import { expect, test } from 'bun:test';
import type {
  HealthResponse,
  Room,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailconnect/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { AppShell } from '../../components/shell/AppShell';
import { setLocale } from '../../lib/i18n';
import { homeEn } from '../../locales/homeEn';
import { homeTranslations } from '../../locales/homeTranslations';
import { ComputerGallery } from './ComputerGallery';
import { inviteAccess } from './DeviceInvites';
import { Invite, inviteScope, publicSetupStep } from './Invite';
import { Meetings } from './Meetings';

const health = { status: 'ok' } as HealthResponse;
const status = {
  self_login: 'demo',
  mode: 'tailnet',
  ready: true,
  magic_dns_name: 'studio.test',
  capabilities: { https_enabled: true },
} as TailnetStatusResponse;
const peer: TailnetPeer = {
  id: 'den',
  hostname: 'Den Linux',
  online: true,
  active: true,
  is_tailassist: true,
  can_remote_control: true,
  login_name: 'demo',
  dns_name: 'den.test',
};
const room = {
  id: 'open',
  title: 'Studio Mac',
  pin: '887103',
  require_pin: true,
  closed: false,
  share_path: '/?room=demo&token=test',
} as Room;

function gallery(...peers: TailnetPeer[]) {
  setLocale('en');
  return renderToStaticMarkup(
    createElement(ComputerGallery, {
      health,
      tailnetStatus: status,
      peers,
      error: null,
      tools: null,
      onInvite() {},
      onConnectPeer: async () => {},
      onDirectRemotePeer: async () => undefined,
    }),
  );
}

test('self never appears in the gallery or prevents the invite action', () => {
  const html = gallery({ ...peer, is_current_machine: true });
  expect(html).not.toContain('<article');
  expect(html).toContain('Add a computer');
});

test('one-click control is only offered for an online, reachable computer of our own', () => {
  const html = gallery(peer);
  expect(html).toContain('>Connect<');
  expect(html).toContain('>View only<');
  for (const change of [
    { online: false },
    { login_name: 'other' },
    { can_remote_control: false },
    { dns_name: undefined },
    { is_tailassist: false },
  ]) {
    const limited = gallery({ ...peer, ...change });
    expect(limited).not.toContain('>Connect<');
    expect(limited).not.toContain('>Wake<');
  }
  expect(gallery({ ...peer, login_name: 'other' })).toContain('>Join<');
});

test('a meeting PIN and invite URL are only offered when the room supplies them', () => {
  setLocale('en');
  const invite = (active?: Room) =>
    renderToStaticMarkup(
      createElement(Invite, {
        room: active,
        status,
        actions: null,
        ready: true,
        onOptions() {},
        onQr() {},
      }),
    );
  expect(invite()).not.toContain('studio.test');
  expect(invite()).toContain('Tailnet only');
  expect(invite()).not.toContain('Copy link');
  expect(invite(room)).toContain('887 103');
  expect(invite(room)).toContain('QR code');
  expect(invite({ ...room, require_pin: false })).not.toContain('887 103');
});

test('meetings put the active room first and omit actions for closed rooms', () => {
  setLocale('en');
  const html = renderToStaticMarkup(
    createElement(Meetings, {
      rooms: [
        { ...room, id: 'closed', title: 'Den Linux', closed: true },
        { ...room, id: 'other', title: 'Workshop PC' },
        room,
      ],
      health,
      tailnetStatus: status,
      error: null,
      activeRoom: room,
      actions: null,
      onOpenSession() {},
      onRefresh: async () => {},
    }),
  );
  expect(html.indexOf('Studio Mac')).toBeLessThan(html.indexOf('Workshop PC'));
  expect(html.indexOf('Workshop PC')).toBeLessThan(html.indexOf('Den Linux'));
  expect(html.match(/>Open</g)).toHaveLength(2);
  expect(html.match(/>End meeting</g)).toHaveLength(2);
});

test('every home translation preserves the English substitutions', () => {
  const params = (s: string) => s.match(/\{\w+\}/g)?.sort() ?? [];
  for (const [language, dict] of Object.entries(homeTranslations)) {
    for (const key of Object.keys(homeEn) as (keyof typeof homeEn)[]) {
      expect(params(dict[key]), `${language}: ${key}`).toEqual(params(homeEn[key]));
    }
  }
});

test('the computer summary excludes this computer and devices outside the current scope', () => {
  const html = gallery(
    { ...peer, tailnet_ips: ['fd::1', '100.64.0.1'], os: 'Linux', direct_addr: 'direct' },
    { ...peer, id: 'tablet', is_tailassist: false },
    { ...peer, id: 'me', is_current_machine: true },
    { ...peer, id: 'away', online: false },
  );
  expect(html).toContain('1 of 2 online');
  expect(html).toContain('Show all devices (3)');
  expect(html).toContain('Linux · Your device');
  expect(html).toContain('Direct link');
  expect(html).toContain('100.64.0.1');
  expect(html).not.toContain('fd::1');
  expect(gallery({ ...peer, dns_name: undefined })).toContain('No Tailscale address for Den Linux');
});

test('host identity owns its address and never reports ready during setup or after a failed refresh', () => {
  const shell = (setupReady: boolean, error: string | null) =>
    renderToStaticMarkup(
      createElement(
        AppShell,
        {
          page: 'home',
          health,
          tailnetStatus: status,
          setupReady,
          error,
          onNavigate() {},
          onComputer() {},
          pendingTotal: 0,
          invite: null,
        },
        null,
      ),
    );
  expect(shell(true, null)).toContain('studio.test');
  expect(shell(true, null)).toContain('Ready');
  expect(shell(false, null)).toContain('Setup needed');
  expect(shell(false, null)).not.toContain('>Ready<');
  expect(shell(true, 'offline')).toContain('Offline');
  expect(shell(true, 'offline')).not.toContain('studio.test');
});

test('a public invitation requires an active public URL, and local meetings stay local', () => {
  const publicRoom = { ...room, mode: 'guest_funnel' } as Room;
  const funnel = { ...status, funnel_active: true, funnel_url: 'https://example.test' };
  expect(inviteScope(publicRoom, funnel)).toBe('home.public');
  expect(inviteScope(publicRoom, { ...funnel, funnel_url: undefined })).toBe('home.privateLink');
  expect(inviteScope(publicRoom, { ...funnel, funnel_active: false })).toBe('home.privateLink');
  expect(inviteScope({ ...room, mode: 'private_tailnet' }, funnel)).toBe('home.privateLink');
  expect(inviteScope({ ...room, mode: 'direct_network' }, funnel)).toBe('home.local');
  expect(inviteScope(publicRoom, null)).toBe('home.unknown');
});

test('saved computers show their connection history without publishing the address or guessing presence', () => {
  setLocale('en');
  const html = renderToStaticMarkup(
    createElement(ComputerGallery, {
      health,
      tailnetStatus: status,
      peers: [],
      error: null,
      tools: null,
      onInvite() {},
      onConnectPeer: async () => {},
      savedTailcatHosts: [
        {
          label: 'Workshop',
          address: 'tc-example-private-address',
          unattended: true,
          lastConnectedAt: '2026-01-01T15:00:00Z',
        },
      ],
    }),
  );
  expect(html).toContain('Workshop');
  expect(html).toContain('Last connected');
  expect(html).toContain('Unattended access');
  expect(html).not.toContain('tc-example-private-address');
  expect(html).not.toContain('>Online<');
  expect(html).not.toContain('>Offline<');
});

test('a failed refresh suppresses stale availability and meeting actions', () => {
  const html = renderToStaticMarkup(
    createElement(ComputerGallery, {
      health,
      tailnetStatus: status,
      peers: [peer],
      error: 'not available',
      tools: null,
      onInvite() {},
      onConnectPeer: async () => {},
    }),
  );
  expect(html).not.toContain('1 of 1 online');
  expect(html).not.toContain('>Join<');
  expect(html).not.toContain('Den Linux');
  const meetings = renderToStaticMarkup(
    createElement(Meetings, {
      health,
      tailnetStatus: status,
      rooms: [room],
      error: 'not available',
      actions: null,
      onOpenSession() {},
      onRefresh: async () => {},
    }),
  );
  expect(meetings).not.toContain('>Open<');
  expect(meetings).not.toContain('End meeting');
  expect(meetings).not.toContain('887 103');
});

test('public invites are set up through one Tailscale approval, with a manual path only as fallback', () => {
  expect(publicSetupStep({ ready: true })).toEqual({ refresh: true });
  expect(publicSetupStep({ ready: false, url: 'https://login.tailscale.com/f/funnel' })).toEqual({
    state: 'waiting',
    open: 'https://login.tailscale.com/f/funnel',
  });
  expect(publicSetupStep({ ready: false })).toEqual({ state: 'manual' });
  expect(publicSetupStep(null)).toEqual({ state: 'manual' });

  setLocale('en');
  const sidebar = (publicSetup: boolean) =>
    renderToStaticMarkup(
      createElement(Invite, {
        status,
        ready: true,
        actions: null,
        publicSetup,
        onOptions() {},
        onQr() {},
      }),
    );
  expect(sidebar(true)).toContain('Turn on public invites');
  expect(sidebar(false)).not.toContain('Turn on public invites');
});

test('adding a computer never asks for configuration variables', () => {
  expect(inviteAccess({ available: false, share_url: 'https://login.tailscale.com/x' })).toEqual({
    links: false,
    shareUrl: 'https://login.tailscale.com/x',
  });
  expect(inviteAccess({})).toEqual({ links: true, shareUrl: undefined });
  for (const dict of [homeEn, ...Object.values(homeTranslations)]) {
    for (const text of Object.values(dict)) expect(text).not.toContain('TAILCONNECT_');
  }
});
