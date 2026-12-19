// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The text of the help: every page that has a page head has an entry, the entries are complete, and what they point to
// (a route, a guide document and its heading) exists.
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { routes } from '@/router'
import { HELP_AREA, HELP_ROUTES, docUrl, loadHelp } from '@/lib/help'
import type { HelpLink, HelpTask, PageHelp } from '@/lib/help/types'
import { readdirSync } from 'node:fs'

// The pages without a page head: the sign-in, the first-run wizard, and the two error pages.
const NO_HEAD = new Set(['login', 'setup', 'forbidden', 'not-found'])
const guide = join(process.cwd(), '..', 'docs', 'guide')

function routeNames(): string[] {
  const names: string[] = []
  const walk = (list: typeof routes): void => {
    for (const r of list) {
      if (typeof r.name === 'string') names.push(r.name)
      if (r.children) walk(r.children)
    }
  }
  walk(routes)
  return names
}

function slug(heading: string): string {
  return heading
    .toLowerCase()
    .replace(/[^\p{L}\p{N} _-]/gu, '')
    .replace(/ /g, '-')
}
function anchors(file: string): Set<string> {
  const out = new Set<string>()
  for (const line of readFileSync(join(guide, file), 'utf8').split('\n')) {
    const m = /^#{1,6}\s+(.*?)\s*$/.exec(line)
    if (m?.[1]) out.add(slug(m[1].replace(/`/g, '')))
  }
  return out
}

async function all(): Promise<[string, PageHelp][]> {
  return Promise.all(
    HELP_ROUTES.map(async (n) => {
      const h = await loadHelp(n)
      expect(h, `help for ${n}`).toBeDefined()
      return [n, h!] as [string, PageHelp]
    }),
  )
}
const tasksOf = (h: PageHelp): HelpTask[] => [
  ...h.tasks,
  ...Object.values(h.tabs ?? {}).flatMap((t) => t.tasks ?? []),
]

describe('the help text', () => {
  it('covers every page of the console that has a page head, and nothing else', () => {
    const wanted = routeNames().filter((n) => !NO_HEAD.has(n))
    expect([...HELP_ROUTES].sort()).toEqual([...wanted].sort())
    expect(Object.keys(HELP_AREA)).toEqual(HELP_ROUTES)
  })

  it('is complete for every page', async () => {
    for (const [name, h] of await all()) {
      expect(h.purpose.length, `${name} purpose`).toBeGreaterThanOrEqual(1)
      expect(h.tasks.length, `${name} tasks`).toBeGreaterThanOrEqual(1)
      for (const t of tasksOf(h)) {
        expect(t.steps.length, `${name}: ${t.title}`).toBeGreaterThanOrEqual(1)
      }
      if (h.defaultTab) expect(h.tabs?.[h.defaultTab], `${name} defaultTab`).toBeDefined()
    }
  })

  it('is plain English with the product spelled right', async () => {
    for (const [name, h] of await all()) {
      const text = JSON.stringify(h)
      // The old spelling in two parts, so that this file does not contain it (brand-files.test.ts).
      expect(text.toLowerCase(), name).not.toContain('king' + 'ress')
      expect(text, name).not.toMatch(/[^\u0020-\u007e\u2014\u2192\u2019\u201c\u201d\u2026]/)
    }
  })

  it('links only to pages of the console', async () => {
    const names = new Set(routeNames())
    for (const [name, h] of await all()) {
      const links: HelpLink[] = [...tasksOf(h).flatMap((t) => t.links ?? [])]
      for (const l of links) {
        const to = l.to as { name?: string }
        expect(
          typeof to === 'object' && to.name && names.has(to.name),
          `${name}: ${l.label}`,
        ).toBeTruthy()
      }
    }
  })

  it('points to guide documents and headings that exist', async () => {
    const files = new Set(readdirSync(guide))
    for (const [name, h] of await all()) {
      for (const d of h.learnMore ?? []) {
        expect(files.has(d.file), `${name}: ${d.file}`).toBe(true)
        if (d.anchor)
          expect(anchors(d.file).has(d.anchor), `${name}: ${d.file}#${d.anchor}`).toBe(true)
        expect(docUrl(d)).toMatch(
          /^https:\/\/github\.com\/KingresDB\/Kingres\/blob\/.+\/kingres\/docs\/guide\//,
        )
      }
    }
    expect(existsSync(guide)).toBe(true)
  })
})
