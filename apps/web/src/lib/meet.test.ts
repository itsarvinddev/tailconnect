import { describe, expect, test } from 'bun:test';
import {
  parseMeetStreamPeerId,
  parseScreenStreamPeerId,
  participantInitials,
  resolveParticipantLabel,
} from './meet';

describe('Meet stream & participant helpers', () => {
  test('separates HostMiniSFU meet streams from screen streams', () => {
    expect(parseMeetStreamPeerId('meet-p_abc123')).toBe('p_abc123');
    expect(parseMeetStreamPeerId('meet-p_host_meet')).toBe('p_host_meet');
    expect(parseMeetStreamPeerId('screen-p_abc123')).toBeNull();
    expect(parseMeetStreamPeerId('tailassist-host')).toBeNull();
    expect(parseMeetStreamPeerId('meet-')).toBeNull();
    expect(parseMeetStreamPeerId('')).toBeNull();
    expect(parseMeetStreamPeerId(undefined)).toBeNull();

    expect(parseScreenStreamPeerId('screen-p_abc123')).toBe('p_abc123');
    expect(parseScreenStreamPeerId('meet-p_abc123')).toBeNull();
    expect(parseScreenStreamPeerId('tailassist-host')).toBeNull();
    expect(parseScreenStreamPeerId('screen-')).toBeNull();
    expect(parseScreenStreamPeerId(undefined)).toBeNull();
  });

  test('resolves participant display labels cleanly', () => {
    const dir = [
      { id: 'p_1', display_name: 'Alice', role: 'guest' },
      { id: 'p_host_meet', display_name: 'ubuntu-box (Host)', role: 'host' },
    ];
    expect(resolveParticipantLabel('p_1', dir)).toBe('Alice');
    expect(resolveParticipantLabel('p_host_meet', dir)).toBe('ubuntu-box (Host)');
    expect(resolveParticipantLabel('p_host_meet', [])).toBe('Host');
    expect(resolveParticipantLabel('p_unknown', dir)).toBe('p_unknown');
  });

  test('computes clean two-letter initials', () => {
    expect(participantInitials('Arvind Sangwan')).toBe('AS');
    expect(participantInitials('Taylor (Host)')).toBe('TA');
    expect(participantInitials('TailConnect (Host)')).toBe('TC');
    expect(participantInitials('Alice')).toBe('AL');
    expect(participantInitials('')).toBe('TC');
  });
});
