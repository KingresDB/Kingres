// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A small, safe reader of the Markdown of release notes (issue 91). It never makes HTML: it returns blocks of plain text that a template shows as text nodes, so nothing in the
// notes can inject markup, a link or a script. Comments (<!-- ... -->, such as the licence lines) are dropped. What it knows: headings, fenced code, bullet and numbered
// lists, paragraphs, and inside a line `code` and **bold**; anything else stays as the text it is.

export type Inline = { kind: 'text' | 'code' | 'bold'; text: string }
export type Block =
  | { kind: 'heading'; level: number; inline: Inline[] }
  | { kind: 'paragraph'; inline: Inline[] }
  | { kind: 'list'; ordered: boolean; items: Inline[][] }
  | { kind: 'code'; text: string }

const MAX_BLOCKS = 2000

/** Drops the HTML comments, also when one runs over several lines. A comment that is never closed drops the rest of the text. */
export function stripComments(text: string): string {
  let out = ''
  let i = 0
  for (;;) {
    const open = text.indexOf('<!--', i)
    if (open < 0) return out + text.slice(i)
    out += text.slice(i, open)
    const close = text.indexOf('-->', open + 4)
    if (close < 0) return out
    i = close + 3
  }
}

export function inlineOf(line: string): Inline[] {
  const out: Inline[] = []
  const re = /`([^`]+)`|\*\*([^*]+)\*\*/g
  let last = 0
  for (let m = re.exec(line); m !== null; m = re.exec(line)) {
    if (m.index > last) out.push({ kind: 'text', text: line.slice(last, m.index) })
    if (m[1] !== undefined) out.push({ kind: 'code', text: m[1] })
    else out.push({ kind: 'bold', text: m[2] ?? '' })
    last = m.index + m[0].length
  }
  if (last < line.length) out.push({ kind: 'text', text: line.slice(last) })
  return out
}

export function parseNotes(source: string): Block[] {
  const lines = stripComments(source).replace(/\r\n?/g, '\n').split('\n')
  const blocks: Block[] = []
  let para: string[] = []
  let list: { ordered: boolean; items: Inline[][] } | null = null
  const flushPara = (): void => {
    if (para.length) blocks.push({ kind: 'paragraph', inline: inlineOf(para.join(' ')) })
    para = []
  }
  const flushList = (): void => {
    if (list) blocks.push({ kind: 'list', ordered: list.ordered, items: list.items })
    list = null
  }
  for (let i = 0; i < lines.length && blocks.length < MAX_BLOCKS; i++) {
    const line = lines[i] ?? ''
    if (/^\s*```/.test(line)) {
      flushPara()
      flushList()
      const code: string[] = []
      for (i++; i < lines.length && !/^\s*```/.test(lines[i] ?? ''); i++) code.push(lines[i] ?? '')
      blocks.push({ kind: 'code', text: code.join('\n') })
      continue
    }
    const h = /^(#{1,6})\s+(.*)$/.exec(line)
    if (h) {
      flushPara()
      flushList()
      blocks.push({
        kind: 'heading',
        level: (h[1] ?? '#').length,
        inline: inlineOf((h[2] ?? '').trim()),
      })
      continue
    }
    const li = /^\s*(?:([-*+])|(\d+)[.)])\s+(.*)$/.exec(line)
    if (li) {
      flushPara()
      const ordered = li[2] !== undefined
      if (list && list.ordered !== ordered) flushList()
      list ??= { ordered, items: [] }
      list.items.push(inlineOf((li[3] ?? '').trim()))
      continue
    }
    if (line.trim() === '') {
      flushPara()
      flushList()
      continue
    }
    flushList()
    para.push(line.trim())
  }
  flushPara()
  flushList()
  return blocks
}
