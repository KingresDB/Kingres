// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The reader of the notes of a release (issue 91): comments are dropped, HTML stays text, the blocks are the few that notes use.
import { describe, expect, it } from 'vitest'
import { parseNotes, stripComments } from '@/lib/safe-markdown'

describe('safe markdown of release notes', () => {
  it('drops the comments, also over several lines and when one is never closed', () => {
    expect(stripComments('a<!-- x -->b<!--\nSPDX\n-->c')).toBe('abc')
    expect(stripComments('keep<!-- never closed\nhidden')).toBe('keep')
  })

  it('reads headings, lists, code and inline code and bold', () => {
    const b = parseNotes(
      '# T\n\npara **b** `c`\nmore\n\n1. one\n2. two\n\n- a\n\n```\n<b>x</b>\n```\n',
    )
    expect(b.map((x) => x.kind)).toEqual(['heading', 'paragraph', 'list', 'list', 'code'])
    expect(b[1]).toMatchObject({
      inline: [
        { kind: 'text', text: 'para ' },
        { kind: 'bold', text: 'b' },
        { kind: 'text', text: ' ' },
        { kind: 'code', text: 'c' },
        { kind: 'text', text: ' more' },
      ],
    })
    expect(b[2]).toMatchObject({ ordered: true })
    expect(b[4]).toEqual({ kind: 'code', text: '<b>x</b>' })
  })

  it('keeps HTML and links as plain text', () => {
    const b = parseNotes('<script>alert(1)</script> [x](javascript:alert(1))')
    expect(b).toHaveLength(1)
    expect(JSON.stringify(b)).toContain('<script>alert(1)</script>')
  })
})
