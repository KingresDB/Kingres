// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.5.1, the console walkthrough of 0.5.0 (agent fix051qa): each defect found with a real browser, with its test.
import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import { endpoints } from '@/api/endpoints'
import AppFooter from '@/components/AppFooter.vue'
import GroupLeaseInfo from '@/components/GroupLeaseInfo.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { ApiError } from '@/api/problem'
import { keys } from '@/api/queries'
import { repositoryWarningText } from '@/lib/backup-text'
import { getState } from '@/mocks/http'
import { mockConfig } from '@/mocks/state'
import { applySwitches } from '@/mocks/switches'
import { renderApp, renderComponent } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())

beforeEach(() => {
  sw('')
  mockConfig.taskDurationMs = 400
})

describe('Backup overview with backup off (Q06, Q07)', () => {
  it('says there are no runs instead of showing the loading skeleton for ever, and offers no "Switch backup off"', async () => {
    await renderApp('/backup')
    expect(await screen.findByTestId('backup-off')).toBeInTheDocument()
    expect(await screen.findByTestId('backup-runs-off')).toHaveTextContent(/backup is off/i)
    expect(screen.queryByTestId('disable-backup')).toBeNull()
  })
})

describe('the words of the lease, the footer and the banners (Q02, Q04, Q08)', () => {
  it('has no space before the colon after "Enforced by server" (Q02)', async () => {
    await renderComponent(GroupLeaseInfo, {
      lease: {
        holder: 'a',
        state: 'held',
        enforced: true,
        remainingMillis: 5000,
        enforcedBy: 'kgq51-1',
      },
      standbyCount: 1,
    })
    const text = (screen.getByTestId('lease-enforcement').textContent ?? '').replace(/\s+/g, ' ')
    expect(text).toMatch(/Enforced by server kgq51-1: the group has a standby/)
  })

  it('does not print "PostgreSQL unknown" for a server that is not set up (Q04)', async () => {
    const harness = await renderComponent(AppFooter)
    harness.queryClient.setQueryData(keys.nodeState, {
      state: 'uninitialized',
      version: '0.5.0',
      postgresVersion: 'unknown',
    })
    expect(await screen.findByText(/KingresDB 0\.5\.0/)).not.toHaveTextContent(/PostgreSQL/)
  })

  it('puts a space between "Rebalance running." and its link (Q08)', async () => {
    await renderApp('/dashboard')
    const added = await endpoints.addServer({
      address: '10.0.0.14:8091',
      setupToken: 'demo-setup-token',
      allowUnpinned: true,
    })
    await waitFor(async () => expect((await endpoints.getTask(added.id)).state).toBe('done'))
    mockConfig.taskDurationMs = 20000
    await endpoints.startRebalance({})
    const banner = await screen.findByTestId('banner-rebalance', {}, { timeout: 8000 })
    expect((banner.textContent ?? '').replace(/\s+/g, ' ')).toMatch(
      /Rebalance running\. Follow progress/,
    )
  })
})

describe('the words of a repository (Q13)', () => {
  it('says what the warning repository_on_data_disk means, without asking to tick a box', () => {
    const text = repositoryWarningText('repository_on_data_disk')
    expect(text).not.toMatch(/repository_on_data_disk/)
    expect(text).not.toMatch(/Tick/)
    expect(text).toMatch(/no protection against the loss of the disk/)
    // another code still gets a sentence, and plain text is left alone
    expect(repositoryWarningText('repository_something_new')).toBe('Repository: something new.')
    expect(repositoryWarningText('The disk is nearly full.')).toBe('The disk is nearly full.')
  })
})

describe('tables and fields that were left unstyled (Q10, Q11, Q12)', () => {
  const src = (p: string) => readFileSync(join(process.cwd(), 'src', p), 'utf8')

  it('every table of the console has the class "table" (the styled one) and no visible caption', () => {
    const files = [
      'components/config/ExtensionsPanel.vue',
      'components/security/CaEscrowPanel.vue',
      ...readdirSync(join(process.cwd(), 'src', 'components', 'warmup')).map(
        (f) => `components/warmup/${f}`,
      ),
    ].filter((f) => f.endsWith('.vue'))
    for (const f of files) {
      const text = src(f)
      for (const m of text.matchAll(/<table\b[^>]*>/g))
        expect(`${f}: ${m[0]}`).toMatch(/class="table"/)
      for (const m of text.matchAll(/<caption\b[^>]*>/g)) expect(`${f}: ${m[0]}`).toMatch(/sr-only/)
    }
  })

  it('an input with no class of its own is styled like .input, and a badge in a field keeps its size', () => {
    const css = src('styles/base.css')
    expect(css).toMatch(/input:where\(\s*:not\(\[class\]\)/)
    expect(css).toMatch(/\.field > \.badge/)
    expect(css).toMatch(/\.table tbody tr:last-child th/)
  })

  it('the Resources cell of the Servers table stays a table cell on a wide screen (Q01)', () => {
    const page = src('pages/ServersPage.vue')
    const wide = /\.resources \{([^}]*)\}/.exec(page)?.[1] ?? ''
    expect(wide).not.toMatch(/display:\s*flex/)
  })
})

describe('the notice of a refused form and the network rules (Q14, Q15, Q16)', () => {
  it('names a field without the slash of its JSON pointer (Q14)', async () => {
    await renderComponent(ProblemNotice, {
      error: new ApiError({
        type: 'about:blank',
        title: 'Validation failed',
        status: 400,
        code: 'validation_failed',
        errors: [{ field: '/newName', message: 'name the new database', code: 'required' }],
      }),
    })
    expect(screen.getByRole('alert')).toHaveTextContent(/newName: name the new database/)
    expect(screen.getByRole('alert')).not.toHaveTextContent(/\/newName/)
  })

  it('puts a space after "The count of open alerts may be incomplete." (Q15)', () => {
    const text = readFileSync(join(process.cwd(), 'src/components/GlobalBanners.vue'), 'utf8')
    expect(text).toMatch(/may be incomplete\.<\/strong>\{\{ ' ' \}\}/)
  })

  it('the rules table of the network access keeps its selects and inputs narrow (Q16)', () => {
    const text = readFileSync(
      join(process.cwd(), 'src/components/security/NetworkPanel.vue'),
      'utf8',
    )
    expect(text).toMatch(/\.rule-select \{\s*width: 9\.5rem/)
    expect(text).toMatch(/td > \.input \{\s*width: 100%/)
  })

  it('puts a space before the size in the drop database dialog', () => {
    const text = readFileSync(join(process.cwd(), 'src', 'pages', 'DatabaseDetailPage.vue'), 'utf8')
    expect(text).toMatch(/>\{\{ ' ' \}\}\(\{\{ formatBytes\(db\.stats\.sizeBytes\) \}\}\)</)
  })
})
