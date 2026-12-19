// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The state of the help panel, shared by the Help button of every page head, the panel in the shell and the
// shortcut. On a wide screen the panel is a side panel and its state is kept in this browser (it stays open from
// page to page); on a narrow screen it is a sheet over the page that is open only until it is closed, so a phone
// does not start every page behind a sheet.
import { effectScope, ref, type Ref } from 'vue'
import { useStoredRef } from './useStoredRef'
import { useMediaQuery } from './useMediaQuery'

type Choice = 'open' | 'closed'
interface Shared {
  stored: Ref<Choice>
  sheet: Ref<boolean>
  narrow: Ref<boolean>
}
let shared: Shared | undefined

function state(): Shared {
  shared ??= effectScope(true).run(() => ({
    stored: useStoredRef<Choice>(
      'help-panel',
      'closed',
      (v): v is Choice => v === 'open' || v === 'closed',
    ),
    sheet: ref(false),
    narrow: useMediaQuery('(max-width: 860px)'),
  }))!
  return shared
}

/** Forget the shared state (tests only). */
export function resetHelpPanel(): void {
  shared = undefined
}

export function useHelpPanel() {
  const s = state()
  const isOpen = (): boolean => (s.narrow.value ? s.sheet.value : s.stored.value === 'open')
  const set = (open: boolean): void => {
    if (s.narrow.value) s.sheet.value = open
    else s.stored.value = open ? 'open' : 'closed'
  }
  return {
    narrow: s.narrow,
    isOpen,
    open: () => set(true),
    close: () => set(false),
    toggle: () => set(!isOpen()),
  }
}
