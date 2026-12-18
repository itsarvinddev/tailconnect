import { describe, expect, mock, test } from 'bun:test';
import type { CrashReportRequest } from './api';
import {
  assetBasename,
  buildCrashReport,
  createCrashReporter,
  errorClassOf,
  installCrashReporter,
  MAX_CRASH_FRAMES,
  MAX_CRASH_POSTS,
  parseStack,
} from './crashReporter';

const V8_STACK = `TypeError: Cannot read properties of undefined (reading 'secret text')
    at onClick (https://studio-mac.tail1234.ts.net/assets/index-B2x9k.js:1:4567)
    at async Promise.all (index 0)
    at new Viewer (https://studio-mac.tail1234.ts.net/assets/Viewer-Cq3.js?v=2:12:9)
    at https://studio-mac.tail1234.ts.net/assets/index-B2x9k.js:3:21
    at Object.<anonymous> (http://127.0.0.1:7443/src/main.tsx:22:5)`;

const GECKO_STACK = `onClick@https://studio-mac.tail1234.ts.net/assets/index-B2x9k.js:1:4567
Viewer/<@https://studio-mac.tail1234.ts.net/assets/Viewer-Cq3.js:12:9
@https://studio-mac.tail1234.ts.net/assets/index-B2x9k.js#frag:3:21
`;

describe('crash stack parsing', () => {
  test('parses Chrome/V8 frames down to function and asset basename', () => {
    expect(parseStack(V8_STACK)).toEqual([
      'onClick@index-B2x9k.js:1:4567',
      'Viewer@Viewer-Cq3.js:12:9',
      '?@index-B2x9k.js:3:21',
      'Object.<anonymous>@main.tsx:22:5',
    ]);
  });

  test('parses WebKit/Firefox frames', () => {
    expect(parseStack(GECKO_STACK)).toEqual([
      'onClick@index-B2x9k.js:1:4567',
      'Viewer/<@Viewer-Cq3.js:12:9',
      '?@index-B2x9k.js:3:21',
    ]);
  });

  test('never includes the message, origin, host or tailnet name', () => {
    const joined = [...parseStack(V8_STACK), ...parseStack(GECKO_STACK)].join('\n');
    expect(joined).not.toContain('secret');
    expect(joined).not.toContain('ts.net');
    expect(joined).not.toContain('127.0.0.1');
    expect(joined).not.toContain('https');
    expect(joined).not.toContain(' ');
  });

  test('caps frame count and length', () => {
    const many = Array.from({ length: 40 }, (_, i) => `    at f${i} (https://h/a.js:1:${i})`);
    expect(parseStack(`Error: x\n${many.join('\n')}`)).toHaveLength(MAX_CRASH_FRAMES);
    const long = parseStack(`${'x'.repeat(400)}@https://h/a.js:1:1`);
    expect(long[0]?.length).toBe(160);
  });

  test('handles empty and odd input', () => {
    expect(parseStack(undefined)).toEqual([]);
    expect(parseStack('')).toEqual([]);
    expect(parseStack('no frames here')).toEqual([]);
    expect(assetBasename('https://h/a/b/c.js?x=1#y')).toBe('c.js');
    expect(assetBasename('')).toBe('?');
  });
});

describe('crash report building', () => {
  test('error_class uses the error name only', () => {
    expect(errorClassOf(new TypeError('secret'))).toBe('TypeError');
    expect(errorClassOf({ name: 'My Error!' })).toBe('Error');
    expect(errorClassOf('string reason')).toBe('Error');
    expect(errorClassOf(null)).toBe('Error');
  });

  test('builds a report without the message', () => {
    const err = new RangeError('typed: hunter2');
    err.stack = V8_STACK;
    const report = buildCrashReport('js_error', err);
    expect(report?.kind).toBe('js_error');
    expect(report?.error_class).toBe('RangeError');
    expect(JSON.stringify(report)).not.toContain('hunter2');
    expect(buildCrashReport('js_rejection', 'plain string')).toBeNull();
  });

  test('deduplicates, caps posts and never throws', () => {
    const posted: CrashReportRequest[] = [];
    const report = createCrashReporter(async (r) => {
      posted.push(r);
      throw new Error('offline');
    });
    const err = new Error('x');
    err.stack = V8_STACK;
    expect(report('js_error', err)).toBe(true);
    expect(report('js_error', err)).toBe(false);
    for (let i = 0; i < 10; i++) {
      const e = new Error('x');
      e.stack = `Error: x\n    at f${i} (https://h/a.js:1:1)`;
      report('js_rejection', e);
    }
    expect(posted).toHaveLength(MAX_CRASH_POSTS);

    const throwing = createCrashReporter(() => {
      throw new Error('sync failure');
    });
    expect(() => throwing('js_error', err)).not.toThrow();
  });

  test('installs error and unhandledrejection listeners', () => {
    const handlers = new Map<string, (event: Event) => void>();
    const target = {
      addEventListener: (type: string, fn: (event: Event) => void) => handlers.set(type, fn),
    } as unknown as Pick<Window, 'addEventListener'>;
    const post = mock(async (_r: CrashReportRequest) => ({ accepted: true }));
    installCrashReporter(target, post);
    const err = new Error('x');
    err.stack = GECKO_STACK;
    handlers.get('error')?.({ error: err } as unknown as Event);
    const rej = new TypeError('y');
    rej.stack = V8_STACK;
    handlers.get('unhandledrejection')?.({ reason: rej } as unknown as Event);
    expect(post).toHaveBeenCalledTimes(2);
    expect(post.mock.calls[0]?.[0].kind).toBe('js_error');
    expect(post.mock.calls[1]?.[0]).toMatchObject({
      kind: 'js_rejection',
      error_class: 'TypeError',
    });
  });
});
