// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The backup fix opens the switch-on dialog over the page. The page is told it was fixed only when the dialog reports that the switch-on
// worked, never when it is cancelled or closed. The dialog itself is replaced by a stub that reports what the real one reports.
import { describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { ApiError } from '@/api/problem'
import ProblemNotice from '@/components/ProblemNotice.vue'
import { renderComponent } from './helpers'

vi.mock('@/components/backup/EnableBackupFlow.vue', () => ({
  default: defineComponent({
    emits: ['close', 'done'],
    setup(_, { emit }) {
      return () =>
        h('div', { role: 'dialog', 'aria-label': 'Switch backup on' }, [
          h('button', { type: 'button', onClick: () => emit('close') }, 'stub-close'),
          h('button', { type: 'button', onClick: () => emit('done') }, 'stub-done'),
        ])
    },
  }),
}))

const refusal = new ApiError({
  type: 'about:blank',
  title: 'Refused',
  status: 409,
  code: 'backup_disabled',
} as never)

async function open() {
  const view = (await renderComponent(ProblemNotice, { error: refusal })) as unknown as {
    emitted: () => Record<string, unknown[]>
  }
  await userEvent.setup().click(await screen.findByTestId('remedy-fix'))
  await screen.findByRole('dialog', { name: /switch backup on/i })
  return view
}

describe('backup is switched on in place', () => {
  it('says nothing was fixed when the dialog is cancelled or closed', async () => {
    const view = await open()
    await userEvent.setup().click(screen.getByText('stub-close'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(view.emitted().fixed).toBeUndefined()
    expect(view.emitted().retry).toBeUndefined()
  })

  it('says it was fixed, once and never as a retry, when the switch-on worked', async () => {
    const view = await open()
    await userEvent.setup().click(screen.getByText('stub-done'))
    await waitFor(() => expect(view.emitted().fixed).toHaveLength(1))
    expect(view.emitted().retry).toBeUndefined()
    // the dialog stays until the person closes it: it shows the result
    expect(screen.getByRole('dialog', { name: /switch backup on/i })).toBeInTheDocument()
  })
})
