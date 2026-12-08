// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The opt-in of the structure operations beside the snapshots of a table (contract 0.50.0, phase 23, design 14.5): shown only for a table that has snapshots, never preselected.
import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import DeleteSnapshotsOption from '@/components/tables/DeleteSnapshotsOption.vue'

describe('the option to delete the snapshots first', () => {
  it('is not there for a table without snapshots', () => {
    render(DeleteSnapshotsOption, { props: { count: undefined } })
    expect(screen.queryByTestId('delete-snapshots')).toBeNull()
  })

  it('names the count, is not checked, and reports the choice', async () => {
    const seen: boolean[] = []
    render(DeleteSnapshotsOption, {
      props: { count: 2, modelValue: false, 'onUpdate:modelValue': (v: boolean) => seen.push(v) },
    })
    expect(screen.getByTestId('delete-snapshots')).toHaveTextContent('Delete the 2 snapshots')
    const box = screen.getByTestId('delete-snapshots-check') as HTMLInputElement
    expect(box.checked).toBe(false)
    await userEvent.setup().click(box)
    expect(seen).toEqual([true])
  })

  it('says snapshot for one', () => {
    render(DeleteSnapshotsOption, { props: { count: 1 } })
    expect(screen.getByTestId('delete-snapshots')).toHaveTextContent('Delete the 1 snapshot of')
  })
})
