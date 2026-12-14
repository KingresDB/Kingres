// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The switch for the shortcuts that are one character without a modifier (`g`, `/` and `?`). WCAG 2.1.4 asks
// that such shortcuts can be turned off. The choice is kept in this browser only; Ctrl K stays whatever it says.
import { effectScope, type Ref } from 'vue'
import { useStoredRef } from './useStoredRef'

type Choice = 'on' | 'off'
let shared: Ref<Choice> | undefined

/** The one shared setting: `on` (the default) or `off`. */
export function useSingleKeyShortcuts(): Ref<Choice> {
  // Made in its own scope: the watch that writes the choice must outlive the component that asked first.
  shared ??= effectScope(true).run(() =>
    useStoredRef<Choice>(
      'single-key-shortcuts',
      'on',
      (v): v is Choice => v === 'on' || v === 'off',
    ),
  )!
  return shared
}
