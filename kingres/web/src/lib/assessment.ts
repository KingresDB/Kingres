// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

/**
 * Splits the text of the statements box at the semicolons that are outside quotes, comments and dollar-quoted text.
 * It is a convenience for the form; the server judges each text again with its own tokenizer, and a text that holds
 * several statements is refused by it when it names a table of the migration.
 */
export function splitStatements(text: string): string[] {
  const out: string[] = []
  let cur = ''
  let i = 0
  const n = text.length
  while (i < n) {
    const c = text[i]!
    const two = text.slice(i, i + 2)
    if (two === '--') {
      const e = text.indexOf('\n', i)
      const stop = e < 0 ? n : e
      cur += text.slice(i, stop)
      i = stop
    } else if (two === '/*') {
      const e = text.indexOf('*/', i + 2)
      const stop = e < 0 ? n : e + 2
      cur += text.slice(i, stop)
      i = stop
    } else if (c === "'" || c === '"') {
      let j = i + 1
      while (j < n) {
        if (text[j] === c) {
          if (text[j + 1] === c) {
            j += 2
            continue
          }
          break
        }
        j++
      }
      cur += text.slice(i, j + 1)
      i = j + 1
    } else if (c === '$') {
      const m = /^\$[A-Za-z_]*\$/.exec(text.slice(i))
      if (m) {
        const e = text.indexOf(m[0], i + m[0].length)
        const stop = e < 0 ? n : e + m[0].length
        cur += text.slice(i, stop)
        i = stop
      } else {
        cur += c
        i++
      }
    } else if (c === ';') {
      if (cur.trim() !== '') out.push(cur.trim())
      cur = ''
      i++
    } else {
      cur += c
      i++
    }
  }
  if (cur.trim() !== '') out.push(cur.trim())
  return out
}
