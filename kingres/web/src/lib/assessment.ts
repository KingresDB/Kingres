// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

/**
 * Splits the text of the statements box at the semicolons that are outside quotes, comments and dollar-quoted text.
 * It follows the tokenizer of the server (ops/assess_sql.go): `E'...'` strings with backslash escapes, block comments
 * that nest, line comments, doubled quotes, and dollar tags that start with a letter or an underscore and go on with
 * letters, digits and underscores (any Unicode letter). The server judges each text again with its own tokenizer, and a
 * text that holds several statements is refused by it when it names a table of the migration.
 */
export function splitStatements(text: string): string[] {
  const out: string[] = []
  let cur = ''
  let i = 0
  const n = text.length
  const isWordStart = (ch: string) => /[\p{L}_]/u.test(ch)
  while (i < n) {
    const c = text[i]!
    const two = text.slice(i, i + 2)
    if (two === '--') {
      const e = text.indexOf('\n', i)
      const stop = e < 0 ? n : e
      cur += text.slice(i, stop)
      i = stop
    } else if (two === '/*') {
      // block comments nest
      let depth = 1
      let j = i + 2
      while (j < n && depth > 0) {
        const t = text.slice(j, j + 2)
        if (t === '/*') {
          depth++
          j += 2
        } else if (t === '*/') {
          depth--
          j += 2
        } else {
          j++
        }
      }
      cur += text.slice(i, j)
      i = j
    } else if (c === "'" || c === '"') {
      // an E string (an E that does not end a longer word) takes a backslash as an escape
      const prev = i > 0 ? text[i - 1]! : ''
      const before = i > 1 ? text[i - 2]! : ''
      const escapes = c === "'" && (prev === 'E' || prev === 'e') && !/[\p{L}\p{N}_$]/u.test(before)
      let j = i + 1
      while (j < n) {
        if (escapes && text[j] === '\\') {
          j += 2
          continue
        }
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
      const m = /^\$(?:[\p{L}_][\p{L}\p{N}_]*)?\$/u.exec(text.slice(i, i + 200))
      const prev = i > 0 ? text[i - 1]! : ''
      if (
        m &&
        !(m[0].length > 2 && /[\p{L}\p{N}_]/u.test(prev)) &&
        (m[0] === '$$' || isWordStart(m[0][1]!))
      ) {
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
