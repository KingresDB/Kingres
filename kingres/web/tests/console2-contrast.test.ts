// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// WCAG 2.2 contrast of the design tokens, computed from tokens.css for the light theme and both forms of the dark
// theme: text and status colours at 4.5:1 (1.4.3), the border of a field and the focus ring at 3:1 (1.4.11).
import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

const css = readFileSync('src/styles/tokens.css', 'utf8')
const vars = (block: string): Record<string, string> =>
  Object.fromEntries(
    [...block.matchAll(/(--[\w-]+):\s*(#[0-9a-fA-F]{6})\b/g)].map((m) => [m[1]!, m[2]!]),
  )
const light = vars(
  css.slice(css.indexOf(':root {'), css.indexOf('@media (prefers-color-scheme: dark)')),
)
const mediaDark = vars(/@media \(prefers-color-scheme: dark\) \{([\s\S]*?)\n\}\n/.exec(css)![1]!)
const attrDark = vars(/:root\[data-theme='dark'\] \{([\s\S]*?)\n\}/.exec(css)![1]!)
const themes = {
  light,
  'dark (media)': { ...light, ...mediaDark },
  'dark (data-theme)': { ...light, ...attrDark },
}

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const c = parseInt(hex.slice(i, i + 2), 16) / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!
}
const ratio = (a: string, b: string): number => {
  const [x, y] = [luminance(a), luminance(b)].sort((p, q) => q - p)
  return (x! + 0.05) / (y! + 0.05)
}

describe.each(Object.entries(themes))('contrast, %s', (_name, v) => {
  it.each(['ok', 'warn', 'danger', 'info', 'neutral'])(
    'status %s: text on its tint and on the surface is 4.5:1',
    (t) => {
      expect(ratio(v[`--c-${t}-fg`]!, v[`--c-${t}-bg`]!)).toBeGreaterThanOrEqual(4.5)
      expect(ratio(v[`--c-${t}-fg`]!, v['--c-surface']!)).toBeGreaterThanOrEqual(4.5)
    },
  )
  it('text, muted text and links are 4.5:1 on the page and on surfaces', () => {
    for (const bg of ['--c-bg', '--c-surface', '--c-surface-2']) {
      expect(ratio(v['--c-text']!, v[bg]!), bg).toBeGreaterThanOrEqual(4.5)
      expect(ratio(v['--c-text-muted']!, v[bg]!), bg).toBeGreaterThanOrEqual(4.5)
    }
    expect(ratio(v['--c-accent']!, v['--c-surface']!)).toBeGreaterThanOrEqual(4.5)
    expect(ratio(v['--c-accent-text']!, v['--c-accent']!)).toBeGreaterThanOrEqual(4.5)
  })
  it('the border of a field and the focus ring are 3:1 on the surface', () => {
    expect(ratio(v['--c-border-strong']!, v['--c-surface']!)).toBeGreaterThanOrEqual(3)
    expect(ratio(v['--c-focus']!, v['--c-surface']!)).toBeGreaterThanOrEqual(3)
  })
})
