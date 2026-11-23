// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The extension console of phase 15 (contract 0.30.0) in a real browser, with the mock API in the page: axe-core in light and dark at
// 1366 and 320 pixels for every state (the cluster page with its three tabs, the preload dialogs with the restart plan and an outage,
// the Extensions tab of a database with disabled switches and their reasons, the plan dialogs, the locks across the console), no
// sideways scrolling of the page, and a dialog that fits the window with its buttons in reach.
import { createRequire } from 'node:module'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import type { Browser, Page } from 'puppeteer-core'
import {
  HA_SWITCHES,
  clickText,
  go,
  launch,
  settled,
  signIn,
  sleep,
  startDevServer,
  type RunningServer,
} from './harness'

const require = createRequire(import.meta.url)
const AXE = require.resolve('axe-core/axe.min.js')
const TAGS = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa', 'best-practice']

let server: RunningServer
let browser: Browser
let page: Page

beforeAll(async () => {
  server = await startDevServer()
  browser = await launch()
  page = await browser.newPage()
  await page.goto(`${server.url}/?latency=0&${HA_SWITCHES}`, { waitUntil: 'networkidle0' })
  await signIn(page)
  await settled(page)
}, 120_000)
afterAll(async () => {
  await browser?.close()
  await server?.close()
})

/** Back to the mock's own extensions (nothing installed by a test, no switch), then the switches asked for. */
async function fresh(switches: string[] = [], shardingOn = false): Promise<void> {
  await page.evaluate(
    (list, sharding) => {
      const w = window as unknown as {
        __kingresMock: {
          state: () => {
            extensions?: unknown
            databases: { info: { name: string; sharding: { enabled: boolean } } }[]
          }
          urlSwitch: (n: string, t: string) => void
        }
        __queryClient: { invalidateQueries: () => unknown }
      }
      const s = w.__kingresMock.state()
      s.extensions = undefined
      const reports = s.databases.find((d) => d.info.name === 'reports')
      if (reports) reports.info.sharding.enabled = sharding
      for (const x of list) w.__kingresMock.urlSwitch('extensions', x)
      void w.__queryClient.invalidateQueries()
    },
    switches,
    shardingOn,
  )
  await sleep(800)
}
/** Waits for a selector; a failure says what the page showed instead. */
const waitFor = async (selector: string) => {
  try {
    await page.waitForSelector(selector, { timeout: 30_000 })
  } catch (error) {
    const shown = await page.evaluate(
      () =>
        (
          document.querySelector('[role="dialog"]') ?? document.querySelector('main')
        )?.textContent?.slice(0, 200) ?? 'nothing',
    )
    throw new Error(
      `${selector} did not appear. At ${await page.evaluate(() => location.href)} the page shows: ${shown}`,
      { cause: error },
    )
  }
}
/** A click by the DOM: a mouse click at 320 pixels can land on the header that covers the element. */
const press = (selector: string) => page.$eval(selector, (el) => (el as HTMLElement).click())
const dialogOpen = async () => {
  await waitFor('[role="dialog"]')
  await sleep(300)
}
const closeDialog = async () => {
  await page
    .evaluate(() => {
      const d = document.querySelector('[role="dialog"]')
      const b = [...(d?.querySelectorAll('button') ?? [])].find((x) =>
        ['Cancel', 'Close', 'Hide (keeps running)'].includes(x.textContent?.trim() ?? ''),
      )
      b?.click()
    })
    .catch(() => undefined)
  await sleep(200)
}

interface State {
  name: string
  route: string
  open: () => Promise<void>
  close?: () => Promise<void>
}

const STATES: State[] = [
  {
    name: 'cluster catalogue',
    route: '/settings/extensions',
    open: async () => {
      await fresh(['changed:plpgsql@10.0.0.12'])
      await waitFor('[data-testid="registry-table"]')
      await sleep(300)
    },
  },
  {
    name: 'cluster preload tab',
    route: '/settings/extensions?tab=preload',
    open: async () => {
      await fresh(['pending'])
      await waitFor('[data-testid="preload-servers"] tbody tr')
      await sleep(300)
    },
  },
  {
    name: 'dashboard: the card of extension alerts, and the alert rows',
    route: '/dashboard',
    open: async () => {
      await fresh(['alerts'])
      await waitFor('[data-testid="extensions-card-counts"]')
      await sleep(300)
    },
  },
  {
    name: 'alerts page: the extension alerts name their extension',
    route: '/alerts',
    open: async () => {
      await fresh(['alerts'])
      await page.waitForFunction(
        () => document.body.textContent?.includes('Extension fixture_index'),
        {
          timeout: 30_000,
        },
      )
      await sleep(300)
    },
  },
  {
    name: 'cluster history tab',
    route: '/settings/extensions?tab=history',
    open: async () => {
      await fresh()
      await sleep(600)
    },
  },
  {
    name: 'preload: add a library, with the restart plan and an outage',
    route: '/settings/extensions?tab=preload',
    open: async () => {
      await fresh(['outage'])
      await waitFor('[data-testid="add-fixture_preload"]')
      await press('[data-testid="add-fixture_preload"]')
      await dialogOpen()
      await waitFor('[data-testid="outage-badge"]')
    },
    close: closeDialog,
  },
  {
    name: 'preload: remove a library, primaries first',
    route: '/settings/extensions?tab=preload',
    open: async () => {
      await fresh()
      await waitFor('[data-testid="remove-pg_stat_statements"]')
      await press('[data-testid="remove-pg_stat_statements"]')
      await dialogOpen()
    },
    close: closeDialog,
  },
  {
    name: 'database tab: disabled switches with reasons (dependents, a feature in use, refused)',
    route: '/databases/shop?tab=extensions',
    open: async () => {
      await fresh(['changed:fixture_types@10.0.0.12'])
      await waitFor('[data-testid="ext-fixture_index"] [data-testid="switch-reason"]')
      await sleep(300)
    },
  },
  {
    name: 'database tab: a database with a lock',
    route: '/databases/reports?tab=extensions',
    open: async () => {
      await fresh(['locked', 'dependents'])
      await waitFor('[data-testid="lock-list"]')
    },
  },
  {
    name: 'database tab: the plan dialog of an extension that locks features',
    route: '/databases/reports?tab=extensions',
    open: async () => {
      await fresh()
      await waitFor('[data-testid="ext-fixture_lock"] [role="switch"]:not([aria-disabled="true"])')
      await press('[data-testid="ext-fixture_lock"] [role="switch"]')
      await waitFor('[data-testid="plan-locks"]')
      await sleep(300)
    },
    close: closeDialog,
  },
  {
    name: 'database tab: the blocked plan of a preload extension, with the library step',
    route: '/databases/shop?tab=extensions',
    open: async () => {
      await fresh(['outage'])
      await waitFor(
        '[data-testid="ext-fixture_preload"] [role="switch"]:not([aria-disabled="true"])',
      )
      await press('[data-testid="ext-fixture_preload"] [role="switch"]')
      await waitFor('[data-testid="add-library"]')
      await sleep(300)
    },
    close: closeDialog,
  },
  {
    name: 'database tab: turning off',
    route: '/databases/reports?tab=extensions',
    open: async () => {
      await fresh()
      await waitFor('[data-testid="ext-fixture_types"] [role="switch"]:not([aria-disabled="true"])')
      await press('[data-testid="ext-fixture_types"] [role="switch"]')
      await waitFor('[data-testid="off-warning"]')
      await sleep(300)
    },
    close: closeDialog,
  },
  {
    name: 'database tab: a feature that could not be checked, and a switch that needs it',
    route: '/databases/reports?tab=extensions',
    open: async () => {
      await fresh(['unknown:sharding'])
      await waitFor('[data-testid="unknown-list"]')
      await waitFor('[data-testid="ext-fixture_lock"] [data-testid="not-checked"]')
    },
  },
  {
    name: 'database page: Distribute table is off because the use could not be checked',
    route: '/databases/reports',
    open: async () => {
      await fresh(['unknown:sharding'], true)
      await page.waitForFunction(
        () =>
          document
            .querySelector('[data-testid="distribute-monthly_totals"]')
            ?.textContent?.includes('Could not be checked on every server'),
        { timeout: 30_000 },
      )
      await sleep(300)
    },
    close: () => fresh(),
  },
  {
    name: 'database page: the actions that an extension locks, with the reason',
    route: '/databases/reports',
    open: async () => {
      await fresh(['locked'], true)
      await page.waitForFunction(
        () =>
          document
            .querySelector('[data-testid="distribute-monthly_totals"]')
            ?.textContent?.includes('Locked by fixture_lock'),
        { timeout: 30_000 },
      )
      await sleep(300)
    },
    close: () => fresh(),
  },
]

async function violations(where: string): Promise<string[]> {
  if (!(await page.evaluate(() => typeof window.axe !== 'undefined')))
    await page.addScriptTag({ path: AXE })
  const result = await page.evaluate(
    (tags) => window.axe.run(document, { runOnly: { type: 'tag', values: tags } }),
    TAGS,
  )
  return result.violations.map(
    (v) =>
      `${where}: ${v.id} (${v.impact}) ${v.help}: ${v.nodes
        .slice(0, 2)
        .map((n) => `${n.target.join(' ')} ${n.html.slice(0, 80)}`)
        .join(' | ')}`,
  )
}

/** How far the page is wider than the window, and which elements stick out of it (outside a scrolling box). */
async function overflow(): Promise<{
  scrollWidth: number
  innerWidth: number
  offenders: string[]
}> {
  return page.evaluate(() => {
    const width = window.innerWidth
    const offenders: string[] = []
    for (const el of Array.from(document.body.querySelectorAll<HTMLElement>('*'))) {
      const r = el.getBoundingClientRect()
      if (r.width === 0 || r.height === 0) continue
      let clipped = false
      for (let p = el.parentElement; p && p !== document.body; p = p.parentElement) {
        const o = getComputedStyle(p).overflowX
        if (o === 'auto' || o === 'scroll' || o === 'hidden') {
          clipped = true
          break
        }
      }
      if (!clipped && r.right > width + 1)
        offenders.push(`${el.tagName.toLowerCase()}.${String(el.className).slice(0, 30)}`)
    }
    return {
      scrollWidth: document.documentElement.scrollWidth,
      innerWidth: width,
      offenders: offenders.slice(0, 5),
    }
  })
}

describe('phase 15 in a real browser', () => {
  it('every state has no axe violation, in light and dark, at 1366 and 320 pixels', async () => {
    const failures: string[] = []
    for (const theme of ['light', 'dark']) {
      await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: theme }])
      for (const width of [1366, 320]) {
        await page.setViewport({ width, height: 800 })
        for (const state of STATES) {
          await go(page, state.route)
          await state.open()
          failures.push(...(await violations(`${state.name} ${theme} ${width}`)))
          await (state.close ?? closeDialog)()
        }
      }
    }
    expect(failures).toEqual([])
  }, 900_000)

  it('no state pushes the page sideways, and a dialog fits the window with its buttons in reach', async () => {
    const failures: string[] = []
    await page.emulateMediaFeatures([{ name: 'prefers-color-scheme', value: 'light' }])
    for (const [width, height] of [
      [1366, 820],
      [320, 640],
    ] as const) {
      await page.setViewport({ width, height })
      for (const state of STATES) {
        await go(page, state.route)
        await state.open()
        const g = await overflow()
        if (g.scrollWidth > g.innerWidth)
          failures.push(
            `${state.name} ${width}: page ${g.scrollWidth} > window ${g.innerWidth} (${g.offenders.join(', ')})`,
          )
        const dialog = await page.evaluate(() => {
          const d = document.querySelector('[role="dialog"]')
          if (!d) return null
          const r = d.getBoundingClientRect()
          const foot = [...d.querySelectorAll('button')].filter((b) => {
            const br = b.getBoundingClientRect()
            return br.width > 0 && br.height > 0
          })
          const last = foot[foot.length - 1]?.getBoundingClientRect()
          return {
            left: r.left,
            right: r.right,
            width: window.innerWidth,
            lastVisible: last ? last.left >= 0 && last.right <= window.innerWidth + 1 : false,
          }
        })
        if (dialog) {
          if (dialog.left < -1 || dialog.right > dialog.width + 1)
            failures.push(`${state.name} ${width}: the dialog is outside the window`)
          if (!dialog.lastVisible)
            failures.push(`${state.name} ${width}: a button is outside the window`)
        }
        await (state.close ?? closeDialog)()
      }
    }
    expect(failures).toEqual([])
  }, 900_000)

  it('the switch can be used with the keyboard and says what it is', async () => {
    await page.setViewport({ width: 1366, height: 800 })
    await go(page, '/databases/reports?tab=extensions')
    await fresh()
    await waitFor('[data-testid="ext-fixture_types"] [role="switch"]')
    const info = await page.evaluate(() => {
      const s = document.querySelector('[data-testid="ext-fixture_types"] [role="switch"]')
      return { label: s?.getAttribute('aria-label'), checked: s?.getAttribute('aria-checked') }
    })
    expect(info).toEqual({ label: 'Turn off fixture_types', checked: 'true' })
    await page.focus('[data-testid="ext-fixture_types"] [role="switch"]')
    await page.keyboard.press('Space')
    await waitFor('[data-testid="off-warning"]')
    await clickText(page, 'Cancel').catch(() => undefined)
  }, 120_000)
})
