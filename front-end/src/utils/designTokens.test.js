import test from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import { tokenColor } from '../styles/tokens.js'

// Generated token outputs legitimately contain the raw values and dark-theme rules.
const GENERATED = new Set(['styles/tokens.css', 'styles/tokens.js'])
// Escaped exceptions must carry a reason. Keep this empty unless a rule truly cannot be tokenized.
const EXEMPTIONS = []

const SRC = fileURLToPath(new URL('..', import.meta.url))

function walk(dir, out) {
  for (const name of readdirSync(dir)) {
    const full = join(dir, name)
    if (statSync(full).isDirectory()) {
      if (name === 'node_modules' || name === 'dist') continue
      walk(full, out)
    } else if (/\.(vue|css|js)$/.test(name)) {
      out.push(full)
    }
  }
  return out
}

function rel(file) {
  return relative(SRC, file).replaceAll('\\', '/')
}

function stripExemptions(text, file) {
  let out = text
  for (const ex of EXEMPTIONS) {
    if (ex.file !== file) continue
    out = out.replace(ex.pattern, '')
  }
  return out
}

test('source files use design tokens instead of raw color literals', () => {
  const violations = []
  for (const file of walk(SRC, [])) {
    const r = rel(file)
    if (r.endsWith('.test.js') || GENERATED.has(r)) continue
    if (r.startsWith('styles/tokens')) continue
    const text = stripExemptions(readFileSync(file, 'utf8'), r)
    const lines = text.split('\n')
    lines.forEach((line, idx) => {
      // `&#9203;` style numeric entities are not colors.
      if (/(?<!&)#(?:[0-9a-fA-F]{3,4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})\b/.test(line) ||
          /\b(?:rgba?|hsla?)\(/.test(line)) {
        violations.push(`${r}:${idx + 1}: ${line.trim().slice(0, 120)}`)
      }
    })
  }
  assert.deepEqual(violations, [], `raw color literals found:\n${violations.join('\n')}`)
})

test('tokenColor resolves light/dark tokens and rejects unknown names', () => {
  assert.equal(tokenColor('appAccent'), '#2F7D63')
  assert.equal(tokenColor('appAccent', true), '#92C8B4')
  assert.throws(() => tokenColor('noSuchToken'), /unknown design token: noSuchToken/)
})

test('components do not carry their own dark-theme color overrides', () => {
  const violations = []
  for (const file of walk(SRC, [])) {
    const r = rel(file)
    if (r.endsWith('.test.js') || GENERATED.has(r) || r.startsWith('styles/tokens')) continue
    if (!/\.(vue|css)$/.test(r)) continue
    const text = readFileSync(file, 'utf8')
    text.split('\n').forEach((line, idx) => {
      if (line.includes('[data-theme="dark"]')) violations.push(`${r}:${idx + 1}: ${line.trim()}`)
    })
  }
  assert.deepEqual(violations, [], `component dark overrides found:\n${violations.join('\n')}`)
})
