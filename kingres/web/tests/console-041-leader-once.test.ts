// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C15: while there is no manager leader the Dashboard says so once, not in every card that failed because of it.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { mockConfig } from '@/mocks/state'
import { renderApp } from './helpers'

describe('the Dashboard without a manager leader', () => {
  it('shows the full notice once', async () => {
    mockConfig.leaderLost = true
    await renderApp('/dashboard')
    await screen.findAllByText('No manager leader')
    await new Promise((r) => setTimeout(r, 300))
    expect(screen.getAllByText('No manager leader')).toHaveLength(1)
    expect(document.querySelectorAll('[data-code="leader_unavailable"]').length).toBeGreaterThan(1)
  })
})
