import { afterEach, describe, expect, test } from 'bun:test';
import { isEditableTarget, loadPttEnabled, savePttEnabled, shouldHandlePttKey } from './ptt';

describe('Meet Push-to-Talk (PTT) key guard & persistence', () => {
  const origWindow = globalThis.window;

  afterEach(() => {
    if (origWindow === undefined) {
      // @ts-expect-error test cleanup
      delete globalThis.window;
    } else {
      globalThis.window = origWindow;
    }
  });

  test('persists and loads PTT enabled state', () => {
    const store = new Map<string, string>();
    globalThis.window = {
      localStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
      },
    } as unknown as Window & typeof globalThis;

    expect(loadPttEnabled()).toBe(false);
    savePttEnabled(true);
    expect(loadPttEnabled()).toBe(true);
    savePttEnabled(false);
    expect(loadPttEnabled()).toBe(false);
  });

  test('identifies editable targets accurately', () => {
    expect(isEditableTarget({ tagName: 'INPUT', readOnly: false } as unknown as EventTarget)).toBe(
      true,
    );
    expect(isEditableTarget({ tagName: 'TEXTAREA' } as unknown as EventTarget)).toBe(true);
    expect(isEditableTarget({ tagName: 'SELECT' } as unknown as EventTarget)).toBe(true);
    expect(
      isEditableTarget({ tagName: 'DIV', isContentEditable: true } as unknown as EventTarget),
    ).toBe(true);
    expect(isEditableTarget({ tagName: 'BUTTON' } as unknown as EventTarget)).toBe(false);
    expect(isEditableTarget({ tagName: 'INPUT', readOnly: true } as unknown as EventTarget)).toBe(
      false,
    );
  });

  test('activates Spacebar PTT only when safe (never during typing or remote HID control)', () => {
    const activeCtx = { pttEnabled: true, remoteControlActive: false };

    expect(shouldHandlePttKey({ code: 'Space', key: ' ' }, 'down', activeCtx)).toBe(true);
    expect(shouldHandlePttKey({ code: 'Space', key: ' ' }, 'up', activeCtx)).toBe(true);

    // Blocks auto-repeat, modifier chords, inputs, remote control, and disabled PTT.
    expect(shouldHandlePttKey({ code: 'Space', repeat: true }, 'down', activeCtx)).toBe(false);
    expect(shouldHandlePttKey({ code: 'Space', ctrlKey: true }, 'down', activeCtx)).toBe(false);
    expect(
      shouldHandlePttKey(
        { code: 'Space', target: { tagName: 'INPUT', readOnly: false } as unknown as EventTarget },
        'down',
        activeCtx,
      ),
    ).toBe(false);
    expect(
      shouldHandlePttKey({ code: 'Space' }, 'down', {
        pttEnabled: true,
        remoteControlActive: true,
      }),
    ).toBe(false);
    expect(
      shouldHandlePttKey({ code: 'Space' }, 'down', {
        pttEnabled: false,
        remoteControlActive: false,
      }),
    ).toBe(false);
  });
});
