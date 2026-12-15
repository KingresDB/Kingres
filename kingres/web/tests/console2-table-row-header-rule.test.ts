// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// `.table th` draws the strong rule of a column header; a row header (`tbody th`) drew it too, so the first cell of
// every row had a darker line under it than the cells beside it. jsdom does not apply the style sheet, so the test
// reads the rule from base.css.
import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

describe('the rule under a row header', () => {
  it('is the hairline of the other cells', () => {
    const css = readFileSync('src/styles/base.css', 'utf8')
    const block = /\.table tbody th \{([^}]*)\}/.exec(css)?.[1] ?? ''
    expect(block).toMatch(/border-bottom:\s*1px solid var\(--c-border\);/)
  })
})
