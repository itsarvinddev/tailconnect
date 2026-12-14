import { expect, test } from 'bun:test';
import type {
  HealthResponse,
  Room,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { setLocale } from '../../lib/i18n';
import { homeEn } from '../../locales/homeEn';
import { homeTranslations } from '../../locales/homeTranslations';
import { ComputerGallery } from './ComputerGallery';
import { Invite } from './Invite';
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
  expect(html).toContain('Invite a device');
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
        address: 'studio.test',
        actions: null,
        ready: true,
        onOptions() {},
        onQr() {},
      }),
    );
  expect(invite()).toContain('studio.test');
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
