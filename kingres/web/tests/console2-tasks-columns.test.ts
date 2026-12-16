// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Tasks table: the id is a row header that base.css gives 9em, and the short columns wrapped, which left the
// kind and the subject a few letters wide ("root _ad min"). jsdom has no layout, so the test checks the
// classes that keep the short columns in one line and the id narrow.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { getState } from '@/mocks/http'
import { createTask } from '@/mocks/state'
import { renderApp } from './helpers'

describe('the columns of the Tasks table', () => {
  it('keeps id, progress, updated and by in one line', async () => {
    createTask(getState(), {
      kind: 'database.drop',
      subject: null,
      steps: ['Drop'],
      apply: () => {},
    })
    await renderApp('/tasks')
    const table = (await screen.findAllByRole('table'))[0] as HTMLElement
    const row = table.querySelector('tbody tr') as HTMLElement
    expect(row.querySelector('th')?.classList.contains('task-id')).toBe(true)
    const cells = Array.from(row.querySelectorAll('td'))
    for (const i of [3, 4, 5])
      expect(cells[i]?.classList.contains('nowrap'), `cell ${i}`).toBe(true)
  })
})
