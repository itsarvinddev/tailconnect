import { describe, expect, test } from 'bun:test';
import type { InputEvent } from '@tailassist/protocol';
import { TouchController } from './touch';
import type { Point } from './zoom';

function rect(left: number, top: number, width: number, height: number): DOMRect {
  return {
    left,
    top,
    width,
    height,
    right: left + width,
    bottom: top + height,
    x: left,
    y: top,
    toJSON: () => ({}),
  };
}

/** Minimal TouchEvent stand-in — the controller only reads `touches`. */
function touchEvent(points: Array<[number, number]>, timeStamp?: number): TouchEvent {
  const touches = points.map(([x, y], identifier) => ({ identifier, clientX: x, clientY: y }));
  return {
    touches: touches as unknown as TouchList,
    changedTouches: touches as unknown as TouchList,
    timeStamp,
  } as unknown as TouchEvent;
}

interface Harness {
  controller: TouchController;
  sent: InputEvent[];
  zooms: Array<{ factor: number; anchor: Point; target: Point }>;
  pans: Array<{ dx: number; dy: number }>;
}

function harness(mode: 'trackpad' | 'direct' = 'trackpad', scale = 1): Harness {
  const sent: InputEvent[] = [];
  const zooms: Array<{ factor: number; anchor: Point; target: Point }> = [];
  const pans: Array<{ dx: number; dy: number }> = [];
  const content = rect(0, 0, 1000, 1000);
  const stage = rect(0, 0, 1000, 1000);
  const controller = new TouchController({
    send: (ev) => sent.push(ev),
    getContentRect: () => content,
    getStageRect: () => stage,
    getScale: () => scale,
    onZoom: (factor, anchor, target) => zooms.push({ factor, anchor, target }),
    onPan: (dx, dy) => pans.push({ dx, dy }),
    onCursor: () => {},
    getModifiers: () => [],
    mode,
  });
  return { controller, sent, zooms, pans };
}

function buttons(sent: InputEvent[]) {
  return sent.filter((ev) => ev.kind === 'mouse_button');
}

function moves(sent: InputEvent[]) {
  return sent.filter((ev) => ev.kind === 'mouse_move');
}

describe('TouchController — single finger', () => {
  test('a tap clicks at the current cursor without moving it', () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    controller.handleTouchEnd(touchEvent([]));

    expect(moves(sent)).toHaveLength(0);
    const pressed = buttons(sent);
    expect(pressed).toHaveLength(2);
    expect(pressed[0]).toMatchObject({ button: 'left', pressed: true, x: 0.5, y: 0.5 });
    expect(pressed[1]).toMatchObject({ button: 'left', pressed: false, x: 0.5, y: 0.5 });
  });

  test('dragging moves the cursor relatively and never clicks', () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    controller.handleTouchMove(touchEvent([[600, 500]]));
    controller.handleTouchMove(touchEvent([[700, 500]]));
    controller.handleTouchEnd(touchEvent([]));

    const moved = moves(sent);
    expect(moved).toHaveLength(2);
    expect(moved[0].x).toBeCloseTo(0.6, 4);
    expect(moved[1].x).toBeCloseTo(0.7, 4);
    expect(moved[0].y).toBeCloseTo(0.5, 4);
    expect(buttons(sent)).toHaveLength(0);
  });

  test('sub-slop jitter does not turn a tap into a move', () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    controller.handleTouchMove(touchEvent([[503, 502]]));
    controller.handleTouchEnd(touchEvent([]));

    expect(moves(sent)).toHaveLength(0);
    expect(buttons(sent)).toHaveLength(2);
  });

  test('direct mode jumps the cursor to the finger', () => {
    const { controller, sent } = harness('direct');
    controller.handleTouchStart(touchEvent([[250, 750]]));
    controller.handleTouchMove(touchEvent([[260, 760]]));
    controller.handleTouchEnd(touchEvent([]));

    const moved = moves(sent);
    expect(moved).toHaveLength(1);
    expect(moved[0].x).toBeCloseTo(0.26, 4);
    expect(moved[0].y).toBeCloseTo(0.76, 4);
  });

  test('the cursor is clamped to the picture', () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    controller.handleTouchMove(touchEvent([[900, 500]]));
    controller.handleTouchMove(touchEvent([[5000, 500]]));

    const moved = moves(sent);
    expect(moved[moved.length - 1].x).toBe(1);
  });

  test('a long press starts a drag and releases on lift', async () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    await Bun.sleep(540);

    const pressed = buttons(sent);
    expect(pressed).toHaveLength(1);
    expect(pressed[0]).toMatchObject({ button: 'left', pressed: true });

    controller.handleTouchMove(touchEvent([[600, 500]]));
    expect(moves(sent).length).toBeGreaterThan(0);

    controller.handleTouchEnd(touchEvent([]));
    const after = buttons(sent);
    expect(after[after.length - 1]).toMatchObject({ button: 'left', pressed: false });
    controller.dispose();
  });
});

describe('TouchController — two fingers', () => {
  test('a two-finger tap right-clicks', () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[400, 500]]));
    controller.handleTouchStart(
      touchEvent([
        [400, 500],
        [600, 500],
      ]),
    );
    controller.handleTouchEnd(touchEvent([]));

    const pressed = buttons(sent);
    expect(pressed).toHaveLength(2);
    expect(pressed[0]).toMatchObject({ button: 'right', pressed: true });
    expect(pressed[1]).toMatchObject({ button: 'right', pressed: false });
  });

  test('spreading the fingers zooms about the midpoint', () => {
    const { controller, zooms } = harness();
    controller.handleTouchStart(
      touchEvent([
        [400, 500],
        [600, 500],
      ]),
    );
    controller.handleTouchMove(
      touchEvent([
        [300, 500],
        [700, 500],
      ]),
    );

    expect(zooms).toHaveLength(1);
    expect(zooms[0].factor).toBeCloseTo(2, 3);
    expect(zooms[0].anchor).toEqual({ x: 500, y: 500 });
    expect(zooms[0].target).toEqual({ x: 500, y: 500 });
  });

  test('parallel two-finger movement scrolls instead of zooming', () => {
    const { controller, sent, zooms } = harness();
    controller.handleTouchStart(
      touchEvent([
        [500, 400],
        [500, 600],
      ]),
    );
    controller.handleTouchMove(
      touchEvent([
        [500, 300],
        [500, 500],
      ]),
    );

    expect(zooms).toHaveLength(0);
    const wheels = sent.filter((ev) => ev.kind === 'mouse_wheel');
    expect(wheels).toHaveLength(1);
    // Fingers moved up by 100px → content scrolls down.
    expect(wheels[0].delta_y).toBe(160);
    expect(wheels[0].delta_x).toBe(0);
  });

  test('a second finger cancels an in-flight drag', async () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    await Bun.sleep(540);
    expect(buttons(sent).some((ev) => ev.pressed)).toBe(true);

    controller.handleTouchStart(
      touchEvent([
        [500, 500],
        [600, 500],
      ]),
    );
    const after = buttons(sent);
    expect(after[after.length - 1]).toMatchObject({ pressed: false });
    controller.dispose();
  });
});

describe('TouchController — three fingers and teardown', () => {
  test('three fingers pan the zoomed picture', () => {
    const { controller, pans } = harness('trackpad', 2);
    controller.handleTouchStart(
      touchEvent([
        [400, 400],
        [500, 400],
        [600, 400],
      ]),
    );
    controller.handleTouchMove(
      touchEvent([
        [420, 430],
        [520, 430],
        [620, 430],
      ]),
    );

    expect(pans).toHaveLength(1);
    expect(pans[0].dx).toBeCloseTo(20, 5);
    expect(pans[0].dy).toBeCloseTo(30, 5);
  });

  test('releaseAll drops held buttons and tells the host to release keys', async () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    await Bun.sleep(540);
    controller.releaseAll();

    const after = buttons(sent);
    expect(after[after.length - 1]).toMatchObject({ pressed: false });
    expect(sent[sent.length - 1]).toEqual({ kind: 'release_all' });
    controller.dispose();
  });

  test('a cancel mid-drag releases the button', async () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[500, 500]]));
    await Bun.sleep(540);
    controller.handleTouchCancel();

    const after = buttons(sent);
    expect(after[after.length - 1]).toMatchObject({ pressed: false });
    controller.dispose();
  });

  test('edge auto-pan only runs in trackpad mode while zoomed', () => {
    // Drag far enough left that the cursor lands inside the 32px edge margin.
    const zoomed = harness('trackpad', 2);
    zoomed.controller.handleTouchStart(touchEvent([[500, 500]]));
    zoomed.controller.handleTouchMove(touchEvent([[30, 500]]));
    expect(zoomed.pans.length).toBeGreaterThan(0);

    const unzoomed = harness('trackpad', 1);
    unzoomed.controller.handleTouchStart(touchEvent([[500, 500]]));
    unzoomed.controller.handleTouchMove(touchEvent([[30, 500]]));
    expect(unzoomed.pans).toHaveLength(0);

    const direct = harness('direct', 2);
    direct.controller.handleTouchStart(touchEvent([[500, 500]]));
    direct.controller.handleTouchMove(touchEvent([[30, 500]]));
    expect(direct.pans).toHaveLength(0);
  });
});

describe('TouchController — trackpad acceleration', () => {
  function swipe(mode: 'trackpad' | 'direct', stepPx: number, stepMs: number): number {
    const { controller, sent } = harness(mode);
    controller.handleTouchStart(touchEvent([[100, 500]], 1000));
    let x = 100;
    let t = 1000;
    for (let i = 0; i < 10; i += 1) {
      x += stepPx;
      t += stepMs;
      controller.handleTouchMove(touchEvent([[x, 500]], t));
    }
    const all = moves(sent);
    return (all[all.length - 1] as { x: number }).x;
  }

  test('slow movement stays 1:1', () => {
    // 2 px per 16 ms is well under the acceleration threshold; the first
    // 10 px are the tap slop and never move the cursor.
    expect(swipe('trackpad', 2, 16)).toBeCloseTo(0.5 + 10 / 1000, 4);
  });

  test('a fast swipe travels further than the finger', () => {
    // 300 px of finger travel on a 1000 px stage.
    const travelled = swipe('trackpad', 30, 8) - 0.5;
    expect(travelled).toBeGreaterThan(0.45);
  });

  test('direct mode is never accelerated', () => {
    expect(swipe('direct', 30, 8)).toBeCloseTo(400 / 1000, 4);
  });

  test('identical timestamps do not produce a jump', () => {
    const { controller, sent } = harness();
    controller.handleTouchStart(touchEvent([[100, 500]], 1000));
    controller.handleTouchMove(touchEvent([[130, 500]], 1000));
    const all = moves(sent);
    expect((all[all.length - 1] as { x: number }).x).toBeCloseTo(0.53, 4);
  });
});
