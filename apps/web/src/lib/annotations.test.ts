import { describe, expect, test } from 'bun:test';
import { AnnotationStore, defaultActorColor, LASER_TTL_MS } from './annotations';

describe('AnnotationStore collaborative laser & stroke engine', () => {
  test('tracks laser trails and prunes expired points cleanly', () => {
    const store = new AnnotationStore();
    store.applyEvent(
      {
        kind: 'laser',
        actor_id: 'p_guest_1',
        actor_name: 'Maya',
        color: '#38BDF8',
        x: 0.25,
        y: 0.5,
      },
      1000,
    );
    store.applyEvent(
      {
        kind: 'laser',
        actor_id: 'p_guest_1',
        actor_name: 'Maya',
        color: '#38BDF8',
        x: 0.4,
        y: 0.6,
      },
      1500,
    );

    expect(store.hasActiveLasers()).toBe(true);
    expect(store.getLasers()[0].points).toHaveLength(2);

    expect(store.prune(1000 + LASER_TTL_MS + 10)).toBe(true);
    expect(store.getLasers()[0].points).toHaveLength(1);
    expect(store.getLasers()[0].points[0].x).toBe(0.4);

    expect(store.prune(1500 + LASER_TTL_MS + 10)).toBe(false);
    expect(store.hasActiveLasers()).toBe(false);
    expect(store.hasContent()).toBe(false);
  });

  test('records strokes, scopes undo to actor, and clears all strokes', () => {
    const store = new AnnotationStore();
    store.applyEvent({
      kind: 'stroke_start',
      stroke_id: 'st_host',
      actor_id: 'p_host',
      actor_name: 'Host',
      color: '#F43F5E',
      x: 0.1,
      y: 0.1,
    });
    store.applyEvent({
      kind: 'stroke_point',
      stroke_id: 'st_host',
      actor_id: 'p_host',
      x: 0.3,
      y: 0.2,
    });
    store.applyEvent({
      kind: 'stroke_end',
      stroke_id: 'st_host',
      actor_id: 'p_host',
      x: 0.35,
      y: 0.25,
    });

    store.applyEvent({
      kind: 'stroke_start',
      stroke_id: 'st_guest',
      actor_id: 'p_guest',
      actor_name: 'Guest',
      color: '#10B981',
      x: 0.7,
      y: 0.7,
    });
    store.applyEvent({
      kind: 'stroke_end',
      stroke_id: 'st_guest',
      actor_id: 'p_guest',
      x: 0.8,
      y: 0.8,
    });

    expect(store.getStrokes()).toHaveLength(2);
    expect(store.getStrokes()[0].points).toHaveLength(3);

    store.applyEvent({ kind: 'undo', actor_id: 'p_host' });
    expect(store.getStrokes()).toHaveLength(1);
    expect(store.getStrokes()[0].id).toBe('st_guest');

    store.applyEvent({ kind: 'clear', actor_id: 'p_host' });
    expect(store.getStrokes()).toHaveLength(0);
    expect(store.hasContent()).toBe(false);
  });

  test('clamps out-of-range coordinates and sanitizes invalid colors', () => {
    const store = new AnnotationStore();
    store.applyEvent(
      {
        kind: 'laser',
        actor_id: 'p_1',
        color: 'javascript:alert(1)',
        x: 5,
        y: -2,
      },
      100,
    );
    const [laser] = store.getLasers();
    expect(laser.points[0].x).toBe(1);
    expect(laser.points[0].y).toBe(0);
    expect(laser.color).toBe(defaultActorColor('p_1'));
  });

  test('notifies subscribers on applyEvent and stops after unsubscribe', () => {
    const store = new AnnotationStore();
    let calls = 0;
    const unsubscribe = store.subscribe(() => {
      calls++;
    });

    store.applyEvent({ kind: 'laser', actor_id: 'p_1', x: 0.2, y: 0.3 }, 100);
    store.applyEvent({ kind: 'clear', actor_id: 'p_1' }, 200);
    expect(calls).toBe(2);

    unsubscribe();
    store.applyEvent({ kind: 'laser', actor_id: 'p_1', x: 0.4, y: 0.5 }, 300);
    expect(calls).toBe(2);
  });
});
