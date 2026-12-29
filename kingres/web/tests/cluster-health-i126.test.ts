// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issues 123 and 126: the warnings of the cluster settings offer to switch the escrow of the CA key on.
import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import SettingsWarnings from '@/components/settings/SettingsWarnings.vue'

const show = (warnings: string[]) =>
  mount(SettingsWarnings, {
    props: { warnings },
    global: {
      plugins: [[VueQueryPlugin, { queryClient: new QueryClient() }]],
      stubs: { GateButton: { template: '<button><slot /></button>' }, ConfirmDialog: true },
    },
  })

describe('SettingsWarnings', () => {
  it('shows nothing without a warning', () => {
    expect(show([]).find('[data-testid="settings-warnings"]').exists()).toBe(false)
  })
  it('offers the escrow for the warning about it, and only for it', () => {
    const w = show(['The escrow is off: kingres-cli ca-escrow set --enabled (setCaEscrow).'])
    expect(w.text()).toContain('The escrow is off')
    expect(w.text()).toContain('Switch escrow on')
    expect(show(['Something else.']).text()).not.toContain('Switch escrow on')
  })
})
