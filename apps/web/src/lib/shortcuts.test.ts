import { describe, expect, test } from 'bun:test';
import { resolveSessionShortcut } from './shortcuts';

describe('session keyboard shortcut resolver', () => {
  const hostIdle = { remoteControlActive: false, modalOpen: false, isHost: true };
  const viewerIdle = { remoteControlActive: false, modalOpen: false, isHost: false };

  test('maps session actions accurately when idle', () => {
    expect(resolveSessionShortcut({ key: 'm' }, hostIdle)).toBe('toggle_mic');
    expect(resolveSessionShortcut({ key: 'V' }, hostIdle)).toBe('toggle_cam');
    expect(resolveSessionShortcut({ key: 'l' }, hostIdle)).toBe('toggle_laser');
    expect(resolveSessionShortcut({ key: 'd' }, hostIdle)).toBe('toggle_pen');
    expect(resolveSessionShortcut({ key: 'r' }, hostIdle)).toBe('toggle_record');
    expect(resolveSessionShortcut({ key: 's' }, hostIdle)).toBe('screenshot');
    expect(resolveSessionShortcut({ key: '1' }, hostIdle)).toBe('stage_screen');
    expect(resolveSessionShortcut({ key: '2' }, hostIdle)).toBe('stage_grid');
    expect(resolveSessionShortcut({ key: '3' }, hostIdle)).toBe('stage_spotlight');
    expect(resolveSessionShortcut({ key: 'f' }, hostIdle)).toBe('toggle_fullscreen');
    expect(resolveSessionShortcut({ key: '?' }, hostIdle)).toBe('toggle_help');
    expect(resolveSessionShortcut({ key: 'h' }, viewerIdle)).toBe('toggle_hud');
    expect(resolveSessionShortcut({ key: 'h' }, hostIdle)).toBe('toggle_hud');
  });

  test('never steals keys during remote HID control, text inputs, or modifier chords', () => {
    const controlling = { remoteControlActive: true, modalOpen: false, isHost: false };
    expect(resolveSessionShortcut({ key: 'm' }, controlling)).toBeNull();
    expect(resolveSessionShortcut({ key: 'Escape' }, controlling)).toBeNull();
    expect(resolveSessionShortcut({ key: '?' }, controlling)).toBeNull();

    expect(resolveSessionShortcut({ key: 'r', ctrlKey: true }, hostIdle)).toBeNull();
    expect(resolveSessionShortcut({ key: 's', metaKey: true }, hostIdle)).toBeNull();
    expect(resolveSessionShortcut({ key: 'm', repeat: true }, hostIdle)).toBeNull();
    expect(
      resolveSessionShortcut(
        { key: 'm', target: { tagName: 'INPUT', readOnly: false } as unknown as EventTarget },
        hostIdle,
      ),
    ).toBeNull();
  });

  test('allows Escape and ? while a modal dialog is open, blocking other actions', () => {
    const modal = { remoteControlActive: false, modalOpen: true, isHost: true };
    expect(resolveSessionShortcut({ key: 'Escape' }, modal)).toBe('escape');
    expect(resolveSessionShortcut({ key: '?' }, modal)).toBe('toggle_help');
    expect(resolveSessionShortcut({ key: 'm' }, modal)).toBeNull();
  });
});
