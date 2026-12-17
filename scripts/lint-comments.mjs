#!/usr/bin/env node
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const policyPath = new URL('../internal/commentlint/policy.json', import.meta.url);
const policySpec = JSON.parse(fs.readFileSync(policyPath, 'utf8'));

const POLICY = {
  maxLines: policySpec.maxLines,
  minWords: policySpec.minWords,
  maxLicenseLine: policySpec.maxLicenseLine,
  syntheticPrefixRe: new RegExp(policySpec.syntheticPrefixPattern, 'i'),
  numberedStepRe: new RegExp(policySpec.numberedStepPattern, 'i'),
  bannerRe: new RegExp(policySpec.bannerPattern),
  jsDocTagRe: new RegExp(policySpec.jsDocTagPattern, 'm'),
  forbiddenRes: policySpec.forbiddenCaseInsensitivePatterns.map((p) => new RegExp(p, 'i')),
  commentedCodeRes: policySpec.commentedCodePatterns.map((p) => new RegExp(p)),
  externalAuthorityRes: [
    ...policySpec.externalAuthoritiesCaseInsensitive.map((p) => new RegExp(p, 'i')),
    ...policySpec.externalAuthoritiesCaseSensitive.map((p) => new RegExp(p)),
  ],
};

const SPDX_RE = /SPDX-License-Identifier\s*:/i;
const LICENSE_HEADER_RE =
  /^(copyright\b|licensed under\b|this program is free software|permission is hereby granted|redistribution and use|.*gpl-3\.0|.*agpl-3\.0|.*bsd-3-clause|.*mit license|.*apache license)/i;
const JS_DIRECTIVE_RE =
  /^(\/\/\s*(biome-ignore(?:-all|-start|-end)?\b|@ts-(?:expect-error|ignore|nocheck|check)\b|eslint-(?:disable|enable)|@vitest-environment\b)|\/\/\/\s*<reference\b|\/\*\s*(biome-ignore(?:-all|-start|-end)?\b|eslint-(?:disable|enable)|(?:v8|c8|istanbul)\s+ignore\b|@vite-ignore\b|@jsxImportSource\b))/;
const CSS_DIRECTIVE_RE = /^\/\*\s*biome-ignore(?:-all|-start|-end)?\b/;

const REGEX_PREV_KEYWORDS = new Set([
  'return',
  'case',
  'throw',
  'typeof',
  'void',
  'delete',
  'in',
  'instanceof',
  'of',
  'await',
  'yield',
  'new',
  'else',
  'do',
  'export',
  'default',
]);

const SKIPPED_DIRS = new Set(['.git', 'node_modules', 'dist', 'bin', '.next', '.agents']);
const SUPPORTED_EXTS = new Set(['.ts', '.tsx', '.js', '.mjs', '.css']);

export function isSupportedPath(filePath) {
  if (path.basename(filePath) === 'next-env.d.ts') return false;
  return SUPPORTED_EXTS.has(path.extname(filePath).toLowerCase());
}

export function checkSource(filePath, src) {
  const ext = path.extname(filePath).toLowerCase();
  if (ext === '.css') {
    return validateTokens(filePath, src, scanCSS(src), isCSSDirective, false);
  }
  if (ext === '.ts' || ext === '.tsx' || ext === '.js' || ext === '.mjs') {
    return validateTokens(
      filePath,
      src,
      scanJS(src, ext === '.tsx'),
      isJSDirective,
      ext === '.tsx',
    );
  }
  return [];
}

function isJSDirective(raw) {
  return JS_DIRECTIVE_RE.test(raw.trim());
}

function isCSSDirective(raw) {
  return CSS_DIRECTIVE_RE.test(raw.trim());
}

function splitBlockLines(raw) {
  let body = raw.trim();
  if (body.startsWith('/*')) body = body.slice(2);
  if (body.endsWith('*/')) body = body.slice(0, -2);
  return body.split('\n').map((line) => {
    let t = line.trim();
    if (t.startsWith('*')) t = t.slice(1).trim();
    return t;
  });
}

function firstLine(s) {
  const idx = s.indexOf('\n');
  return idx >= 0 ? s.slice(0, idx) : s;
}

function summarizeSnippet(s) {
  const line = firstLine(s).trim();
  return line.length > 72 ? `${line.slice(0, 69)}...` : line;
}

function stripLinePrefix(raw) {
  const s = raw.trim();
  return s.startsWith('//') ? s.slice(2).trim() : s;
}

function hasCodeBeforeCol(srcLines, line, col, allowJSXBrace) {
  if (line < 1 || line > srcLines.length) return false;
  const row = srcLines[line - 1];
  const prefix = row.slice(0, Math.max(0, col - 1)).trim();
  if (!prefix) return false;
  if (allowJSXBrace && prefix === '{') return false;
  return true;
}

function groupTokens(srcLines, tokens, isDirective, allowJSXBrace) {
  const groups = [];
  let cur = null;
  let lastLine = -10;
  let lastCol = -1;

  const flush = () => {
    if (cur) {
      groups.push(cur);
      cur = null;
    }
  };

  for (const tok of tokens) {
    const trailing = hasCodeBeforeCol(srcLines, tok.line, tok.col, allowJSXBrace && tok.isBlock);
    if (tok.isShebang) {
      flush();
      groups.push({
        line: tok.line,
        rawFirst: tok.raw,
        lines: [tok.raw],
        isBlock: false,
        isJSDoc: false,
        isShebang: true,
        isTrailing: false,
      });
      continue;
    }
    if (isDirective(tok.raw)) {
      flush();
      groups.push({
        line: tok.line,
        rawFirst: firstLine(tok.raw),
        lines: tok.isBlock ? splitBlockLines(tok.raw) : [stripLinePrefix(tok.raw)],
        isBlock: tok.isBlock,
        isJSDoc: false,
        isShebang: false,
        isTrailing: trailing,
      });
      continue;
    }
    if (tok.isBlock) {
      flush();
      groups.push({
        line: tok.line,
        rawFirst: firstLine(tok.raw),
        lines: splitBlockLines(tok.raw),
        isBlock: true,
        isJSDoc: tok.isJSDoc,
        isShebang: false,
        isTrailing: trailing,
      });
      continue;
    }
    if (trailing) {
      flush();
      groups.push({
        line: tok.line,
        rawFirst: tok.raw,
        lines: [stripLinePrefix(tok.raw)],
        isBlock: false,
        isJSDoc: false,
        isShebang: false,
        isTrailing: true,
      });
      continue;
    }
    if (cur && tok.line === lastLine + 1 && tok.col === lastCol) {
      cur.lines.push(stripLinePrefix(tok.raw));
      lastLine = tok.line;
      continue;
    }
    flush();
    cur = {
      line: tok.line,
      rawFirst: tok.raw,
      lines: [stripLinePrefix(tok.raw)],
      isBlock: false,
      isJSDoc: false,
      isShebang: false,
      isTrailing: false,
    };
    lastLine = tok.line;
    lastCol = tok.col;
  }
  flush();
  return groups;
}

function isLicenseHeader(group) {
  if (group.line > POLICY.maxLicenseLine) return false;
  return group.lines.some((line) => {
    const t = line.trim();
    return SPDX_RE.test(t) || LICENSE_HEADER_RE.test(t);
  });
}

function hasExternalAuthority(text) {
  return POLICY.externalAuthorityRes.some((re) => re.test(text));
}

function validateGroup(group, isDirective) {
  if (group.isShebang || isDirective(group.rawFirst) || isLicenseHeader(group)) {
    return null;
  }
  if (group.isTrailing) {
    return 'disallowed trailing comment; remove it or place an external-constraint comment on its own line above';
  }
  if (group.isJSDoc) {
    return 'disallowed docblock comment; remove it or fix the code/API instead';
  }
  const nonEmptyLines = group.lines.map((l) => l.trim()).filter(Boolean);
  if (nonEmptyLines.length === 0) {
    return 'disallowed empty comment';
  }
  const nonEmpty = nonEmptyLines[0];
  const fullText = nonEmptyLines.join('\n');
  const joined = nonEmptyLines.join(' ');

  if (POLICY.syntheticPrefixRe.test(nonEmpty)) {
    return 'disallowed synthetic External(...) prefix; state the external constraint in plain prose';
  }
  if (POLICY.bannerRe.test(fullText)) {
    return 'disallowed banner/section comment; remove it';
  }
  if (POLICY.numberedStepRe.test(nonEmpty)) {
    return 'disallowed numbered step comment; structure the code instead';
  }
  if (POLICY.jsDocTagRe.test(fullText)) {
    return 'disallowed doc tag comment; express contracts in types/APIs instead';
  }
  if (POLICY.forbiddenRes.some((re) => re.test(fullText))) {
    return 'disallowed hack/TODO/internal-rule comment; fix the code, type, API, or lint rule instead';
  }
  for (const line of nonEmptyLines) {
    if (POLICY.commentedCodeRes.some((re) => re.test(line))) {
      return 'disallowed commented-out code; delete it';
    }
  }
  if (nonEmptyLines.length > POLICY.maxLines) {
    return `comment exceeds ${POLICY.maxLines} lines; keep external constraint notes concise`;
  }
  if (joined.split(/\s+/).filter(Boolean).length < POLICY.minWords) {
    return 'disallowed short/label comment; remove it or explain a concrete external constraint';
  }
  if (!hasExternalAuthority(joined)) {
    return 'disallowed comment; remove it, fix the code/API/type/lint rule, or reference the concrete external OS/browser/spec/dependency constraint';
  }
  return null;
}

function validateTokens(filePath, src, tokens, isDirective, allowJSXBrace) {
  const srcLines = src.split('\n');
  const violations = [];
  for (const group of groupTokens(srcLines, tokens, isDirective, allowJSXBrace)) {
    const reason = validateGroup(group, isDirective);
    if (reason) {
      violations.push({
        path: filePath,
        line: group.line,
        reason,
        snippet: summarizeSnippet(group.rawFirst),
      });
    }
  }
  return violations;
}

function scanCSS(src) {
  const tokens = [];
  let line = 1;
  let col = 1;
  let i = 0;

  const advance = (ch) => {
    if (ch === '\n') {
      line += 1;
      col = 1;
    } else {
      col += 1;
    }
  };

  while (i < src.length) {
    const ch = src[i];
    if (ch === '"' || ch === "'") {
      const quote = ch;
      advance(ch);
      i += 1;
      while (i < src.length) {
        if (src[i] === '\\' && i + 1 < src.length) {
          advance(src[i]);
          advance(src[i + 1]);
          i += 2;
          continue;
        }
        const c = src[i];
        advance(c);
        i += 1;
        if (c === quote) break;
      }
      continue;
    }
    if (ch === '/' && src[i + 1] === '*') {
      const startLine = line;
      const startCol = col;
      const start = i;
      advance(src[i]);
      advance(src[i + 1]);
      i += 2;
      while (i < src.length) {
        if (src[i] === '*' && src[i + 1] === '/') {
          advance(src[i]);
          advance(src[i + 1]);
          i += 2;
          break;
        }
        advance(src[i]);
        i += 1;
      }
      const raw = src.slice(start, i);
      tokens.push({
        line: startLine,
        col: startCol,
        raw,
        isBlock: true,
        isJSDoc: raw.startsWith('/**') && !raw.startsWith('/**/'),
        isShebang: false,
      });
      continue;
    }
    advance(ch);
    i += 1;
  }
  return tokens;
}

function isIdentStart(ch) {
  return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch === '_' || ch === '$';
}

function isIdentPart(ch) {
  return isIdentStart(ch) || (ch >= '0' && ch <= '9');
}

function isJSXTagNamePart(ch) {
  return isIdentPart(ch) || ch === '.' || ch === '-' || ch === ':';
}

function looksLikeJSXOpeningTag(src, ltPos) {
  const n = src.length;
  let p = ltPos + 1;
  if (p >= n) return false;
  if (src[p] === '>') return true;
  if (!isIdentStart(src[p])) return false;

  while (p < n && isJSXTagNamePart(src[p])) p += 1;

  if (p < n && src[p] === ',') return false;
  if (p < n && /\s/.test(src[p])) {
    let q = p;
    while (q < n && /\s/.test(src[q])) q += 1;
    if (src.startsWith('extends', q) && !isIdentPart(src[q + 7] ?? '')) return false;
  }

  if (p < n && src[p] === '<') {
    let angle = 1;
    p += 1;
    while (p < n && angle > 0) {
      if (src[p] === '"' || src[p] === "'") {
        const quote = src[p++];
        while (p < n && src[p] !== quote && src[p] !== '\n') {
          if (src[p] === '\\') p += 1;
          p += 1;
        }
        if (p < n) p += 1;
        continue;
      }
      if (src[p] === '<') angle += 1;
      else if (src[p] === '>') angle -= 1;
      else if (src[p] === ';') return false;
      p += 1;
    }
    if (angle !== 0) return false;
  }

  let brace = 0;
  while (p < n) {
    const ch = src[p];
    if (ch === '"' || ch === "'") {
      const quote = ch;
      p += 1;
      while (p < n && src[p] !== quote) {
        if (src[p] === '\\') p += 1;
        p += 1;
      }
      if (p >= n) return false;
      p += 1;
      continue;
    }
    if (ch === '`') {
      p += 1;
      while (p < n && src[p] !== '`') {
        if (src[p] === '\\') p += 1;
        p += 1;
      }
      if (p >= n) return false;
      p += 1;
      continue;
    }
    if (ch === '{') {
      brace += 1;
      p += 1;
      continue;
    }
    if (ch === '}') {
      if (brace === 0) return false;
      brace -= 1;
      p += 1;
      continue;
    }
    if (brace === 0) {
      if (ch === '/' && src[p + 1] === '>') return true;
      if (ch === '>') return true;
      if (ch === ';' || (ch === '&' && src[p + 1] === '&') || (ch === '|' && src[p + 1] === '|')) {
        return false;
      }
      if (ch === '=' && src[p + 1] === '>') return false;
    }
    p += 1;
  }
  return false;
}

function scanJS(src, isTSX) {
  const tokens = [];
  let line = 1;
  let col = 1;
  let i = 0;
  let prevAllowsRegex = true;
  const contextStack = [];

  const topContext = () => (contextStack.length > 0 ? contextStack[contextStack.length - 1] : null);

  const advance = (ch) => {
    if (ch === '\n') {
      line += 1;
      col = 1;
    } else {
      col += 1;
    }
  };

  const scanQuotedString = (quote) => {
    advance(quote);
    i += 1;
    while (i < src.length) {
      if (src[i] === '\\' && i + 1 < src.length) {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        continue;
      }
      const c = src[i];
      advance(c);
      i += 1;
      if (c === quote || c === '\n') break;
    }
  };

  const scanLineComment = () => {
    const startLine = line;
    const startCol = col;
    const start = i;
    while (i < src.length && src[i] !== '\n') {
      advance(src[i]);
      i += 1;
    }
    tokens.push({
      line: startLine,
      col: startCol,
      raw: src.slice(start, i),
      isBlock: false,
      isJSDoc: false,
      isShebang: false,
    });
  };

  const scanBlockComment = () => {
    const startLine = line;
    const startCol = col;
    const start = i;
    advance(src[i]);
    advance(src[i + 1]);
    i += 2;
    while (i < src.length) {
      if (src[i] === '*' && src[i + 1] === '/') {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        break;
      }
      advance(src[i]);
      i += 1;
    }
    const raw = src.slice(start, i);
    tokens.push({
      line: startLine,
      col: startCol,
      raw,
      isBlock: true,
      isJSDoc: raw.startsWith('/**') && !raw.startsWith('/**/'),
      isShebang: false,
    });
  };

  const scanTemplateBody = () => {
    while (i < src.length) {
      const ch = src[i];
      if (ch === '\\' && i + 1 < src.length) {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        continue;
      }
      if (ch === '`') {
        advance(ch);
        i += 1;
        prevAllowsRegex = false;
        return;
      }
      if (ch === '$' && src[i + 1] === '{') {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        contextStack.push({ kind: 'template', braceDepth: 0 });
        prevAllowsRegex = true;
        return;
      }
      advance(ch);
      i += 1;
    }
  };

  if (src.startsWith('#!')) {
    const end = src.indexOf('\n');
    const stop = end < 0 ? src.length : end;
    tokens.push({
      line: 1,
      col: 1,
      raw: src.slice(0, stop),
      isBlock: false,
      isJSDoc: false,
      isShebang: true,
    });
    while (i < stop) {
      advance(src[i]);
      i += 1;
    }
  }

  while (i < src.length) {
    const ch = src[i];
    const ctx = topContext();

    if (ctx?.kind === 'jsxText') {
      if (ch === '{') {
        advance(ch);
        i += 1;
        contextStack.push({ kind: 'jsxExpr', braceDepth: 0 });
        prevAllowsRegex = true;
        continue;
      }
      if (ch === '<' && src[i + 1] === '/') {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        while (i < src.length && src[i] !== '>') {
          advance(src[i]);
          i += 1;
        }
        if (i < src.length && src[i] === '>') {
          advance(src[i]);
          i += 1;
        }
        contextStack.pop();
        prevAllowsRegex = false;
        continue;
      }
      if (ch === '<' && src[i + 1] === '>') {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        contextStack.push({ kind: 'jsxText' });
        continue;
      }
      if (ch === '<' && isIdentStart(src[i + 1] ?? '')) {
        advance(ch);
        i += 1;
        contextStack.push({ kind: 'jsxTag', angleDepth: 0 });
        continue;
      }
      advance(ch);
      i += 1;
      continue;
    }

    if (ctx?.kind === 'jsxTag') {
      if (ch === '"' || ch === "'") {
        scanQuotedString(ch);
        continue;
      }
      if (ch === '{') {
        advance(ch);
        i += 1;
        contextStack.push({ kind: 'jsxExpr', braceDepth: 0 });
        prevAllowsRegex = true;
        continue;
      }
      if (ch === '/' && src[i + 1] === '/') {
        scanLineComment();
        continue;
      }
      if (ch === '/' && src[i + 1] === '*') {
        scanBlockComment();
        continue;
      }
      if (ch === '<') {
        ctx.angleDepth += 1;
        advance(ch);
        i += 1;
        continue;
      }
      if (ch === '>' && ctx.angleDepth > 0) {
        ctx.angleDepth -= 1;
        advance(ch);
        i += 1;
        continue;
      }
      if (ch === '/' && src[i + 1] === '>' && ctx.angleDepth === 0) {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        contextStack.pop();
        prevAllowsRegex = false;
        continue;
      }
      if (ch === '>' && ctx.angleDepth === 0) {
        advance(ch);
        i += 1;
        contextStack[contextStack.length - 1] = { kind: 'jsxText' };
        continue;
      }
      advance(ch);
      i += 1;
      continue;
    }

    if (ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n') {
      advance(ch);
      i += 1;
      continue;
    }

    if (ch === '/' && src[i + 1] === '/') {
      scanLineComment();
      continue;
    }

    if (ch === '/' && src[i + 1] === '*') {
      scanBlockComment();
      continue;
    }

    if (ch === '"' || ch === "'") {
      scanQuotedString(ch);
      prevAllowsRegex = false;
      continue;
    }

    if (ch === '`') {
      advance(ch);
      i += 1;
      scanTemplateBody();
      continue;
    }

    if (isTSX && ch === '<' && prevAllowsRegex) {
      if (src[i + 1] === '>') {
        advance(src[i]);
        advance(src[i + 1]);
        i += 2;
        contextStack.push({ kind: 'jsxText' });
        continue;
      }
      if (looksLikeJSXOpeningTag(src, i)) {
        advance(ch);
        i += 1;
        contextStack.push({ kind: 'jsxTag', angleDepth: 0 });
        continue;
      }
    }

    if (ch === '/' && prevAllowsRegex) {
      advance(ch);
      i += 1;
      let inClass = false;
      while (i < src.length) {
        const c = src[i];
        if (c === '\\' && i + 1 < src.length) {
          advance(src[i]);
          advance(src[i + 1]);
          i += 2;
          continue;
        }
        if (c === '\n') break;
        if (c === '[') inClass = true;
        else if (c === ']') inClass = false;
        else if (c === '/' && !inClass) {
          advance(c);
          i += 1;
          while (i < src.length && isIdentStart(src[i])) {
            advance(src[i]);
            i += 1;
          }
          break;
        }
        advance(c);
        i += 1;
      }
      prevAllowsRegex = false;
      continue;
    }

    if (ch === '{') {
      if (ctx && (ctx.kind === 'template' || ctx.kind === 'jsxExpr')) {
        ctx.braceDepth += 1;
      }
      advance(ch);
      i += 1;
      prevAllowsRegex = true;
      continue;
    }

    if (ch === '}') {
      advance(ch);
      i += 1;
      if (ctx && (ctx.kind === 'template' || ctx.kind === 'jsxExpr')) {
        if (ctx.braceDepth === 0) {
          contextStack.pop();
          if (ctx.kind === 'template') {
            scanTemplateBody();
          }
          continue;
        }
        ctx.braceDepth -= 1;
      }
      prevAllowsRegex = true;
      continue;
    }

    if (isIdentStart(ch)) {
      const start = i;
      while (i < src.length && isIdentPart(src[i])) {
        advance(src[i]);
        i += 1;
      }
      const word = src.slice(start, i);
      prevAllowsRegex = REGEX_PREV_KEYWORDS.has(word);
      continue;
    }

    if (ch >= '0' && ch <= '9') {
      while (i < src.length && /[0-9a-zA-Z._]/.test(src[i])) {
        advance(src[i]);
        i += 1;
      }
      prevAllowsRegex = false;
      continue;
    }

    if (ch === ')' || ch === ']') {
      advance(ch);
      i += 1;
      prevAllowsRegex = false;
      continue;
    }

    if ((ch === '+' && src[i + 1] === '+') || (ch === '-' && src[i + 1] === '-')) {
      advance(src[i]);
      advance(src[i + 1]);
      i += 2;
      prevAllowsRegex = false;
      continue;
    }

    advance(ch);
    i += 1;
    prevAllowsRegex = true;
  }

  return tokens;
}

function hasSkippedDir(filePath) {
  return filePath.split(/[\\/]/).some((seg) => SKIPPED_DIRS.has(seg));
}

function collectTargets(args) {
  if (args.length === 0) {
    try {
      const out = execFileSync('git', ['ls-files', '--cached', '--others', '--exclude-standard'], {
        encoding: 'utf8',
      });
      return [
        ...new Set(
          out
            .split('\n')
            .map((l) => l.trim())
            .filter((l) => l && !hasSkippedDir(l) && fs.existsSync(l)),
        ),
      ].sort();
    } catch {
      args = ['.'];
    }
  }

  const seen = new Set();
  const out = [];

  const walk = (target) => {
    const stat = fs.statSync(target);
    if (!stat.isDirectory()) {
      const normalized = path.normalize(target);
      if (!seen.has(normalized)) {
        seen.add(normalized);
        out.push(normalized);
      }
      return;
    }
    for (const entry of fs.readdirSync(target, { withFileTypes: true })) {
      if (entry.isDirectory()) {
        if (SKIPPED_DIRS.has(entry.name)) continue;
        walk(path.join(target, entry.name));
      } else {
        const full = path.normalize(path.join(target, entry.name));
        if (!seen.has(full)) {
          seen.add(full);
          out.push(full);
        }
      }
    }
  };

  for (const arg of args) {
    walk(arg);
  }
  return out.sort();
}

function main() {
  const targets = collectTargets(process.argv.slice(2));
  const violations = [];
  for (const filePath of targets) {
    if (!isSupportedPath(filePath)) continue;
    const src = fs.readFileSync(filePath, 'utf8');
    violations.push(...checkSource(filePath, src));
  }
  if (violations.length > 0) {
    for (const v of violations) {
      console.error(`${v.path}:${v.line}: ${v.reason} (${v.snippet})`);
    }
    console.error(`lint-comments: found ${violations.length} disallowed comment(s)`);
    process.exit(1);
  }
}

const selfPath = fileURLToPath(import.meta.url);
if (process.argv[1] && path.resolve(process.argv[1]) === selfPath) {
  main();
}
