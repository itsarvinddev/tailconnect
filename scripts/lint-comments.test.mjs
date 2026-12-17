import assert from 'node:assert/strict';
import test from 'node:test';
import { checkSource } from './lint-comments.mjs';

test('allows license headers, lint/type directives, and concise external constraints in TS/JS', () => {
  const src = `#!/usr/bin/env node
// SPDX-License-Identifier: AGPL-3.0-only
/// <reference types="vite/client" />

// Safari starts AudioContext suspended until a user gesture
// and requires an explicit resume call.
const url = 'https://example.com // literal';
const re = /^https?:\\/\\//i;
// biome-ignore lint/a11y/useMediaCaption: live peer-to-peer voice stream
const x = 1;
const tpl = \`prefix \${re.test(url) ? 'a // b' : 'c'} suffix\`;
export { tpl, x };
`;
  assert.deepEqual(checkSource('sample.ts', src), []);
});

test('rejects docblocks, narration, trailing comments, synthetic prefixes, code, TODOs, and internal rules', () => {
  const cases = [
    ['restating comment', '// Increment the retry counter before returning.\nlet x = 1;\n'],
    ['jsdoc block', '/** Safari starts AudioContext suspended. */\nexport const f = () => 1;\n'],
    ['banner', '// ------ Safari Helpers ------\nexport const f = () => 1;\n'],
    ['numbered step', '// 1. Resume the Safari AudioContext.\nexport const f = () => 1;\n'],
    ['trailing comment', 'export const x = 1; // Safari default timeout value\n'],
    [
      'synthetic external prefix',
      '// External (Safari): AudioContext starts suspended.\nexport const x = 1;\n',
    ],
    [
      'internal rule',
      '// Never spread this object into Chromium analytics.\nexport const x = {};\n',
    ],
    ['lock rule', '// Caller must hold the lock before calling WebRTC.\nexport const x = 1;\n'],
    ['todo comment', '// TODO: clean up after Chrome fixes this.\nexport const x = 1;\n'],
    ['workaround comment', '// Workaround for Safari focus bug.\nexport const x = 1;\n'],
    ['commented out code', '// const oldValue = computeLatency(a, b);\nexport const x = 1;\n'],
    [
      'exceeds max lines',
      '// Safari line one.\n// Line two.\n// Line three.\n// Line four.\nexport const x = 1;\n',
    ],
    ['short label comment', '// Safari bug\nexport const x = 1;\n'],
    [
      'smuggled comment under directive',
      '// @ts-expect-error test\n// cleanup helper\nexport const x = 1;\n',
    ],
  ];

  for (const [name, src] of cases) {
    const violations = checkSource('bad.ts', src);
    assert.equal(
      violations.length,
      1,
      `${name}: expected 1 violation, got ${JSON.stringify(violations)}`,
    );
  }
});

test('checks CSS comments accurately', () => {
  const ok = `/* biome-ignore lint/complexity/noImportantStyles: honor reduced motion */
/* iOS Safari 100vh includes the collapsing address bar, so use 100dvh. */
.a { content: "/* not a comment */"; }
`;
  assert.deepEqual(checkSource('app.css', ok), []);

  const bad = `/* Layout styles */\n.a { color: red; }\n`;
  assert.equal(checkSource('app.css', bad).length, 1);

  const trailing = `.a { color: red; } /* iOS Safari fallback color value */\n`;
  assert.equal(checkSource('app.css', trailing).length, 1);
});

test('handles TSX JSX text, expressions, generics, closing tags, and regex literals cleanly', () => {
  const ok = `export function View<T,>(props: { items: T[] }) {
  const isHttp = /^https?:\\/\\//i.test('https://tailconnect.dev');
  const lt = props.items.length < 10 && props.items.length > 0;
  return (
    <div title={isHttp ? 'a' : 'b'}>
      https://example.com // literal text in JSX, not a comment
      <span>a /* also literal JSX text */ b</span>
      {/* biome-ignore lint/a11y/useMediaCaption: live audio */}
      {lt ? <span /> : null}
    </div>
  );
}
`;
  assert.deepEqual(checkSource('View.tsx', ok), []);

  const badJsxComment = `export function View() {
  return (
    <div>
      {/* useless JSX narration comment */}
    </div>
  );
}
`;
  assert.equal(checkSource('View.tsx', badJsxComment).length, 1);
});
