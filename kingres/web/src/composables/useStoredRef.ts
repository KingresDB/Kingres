// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A ref that remembers its value in this browser (a filter, a sort order), so the page comes back as the
// user left it. Only a value that `accept` says is valid is taken back; storage that is blocked is ignored.
import { ref, watch, type Ref } from 'vue'

const PREFIX = 'kingres.ui.'

export function useStoredRef<T extends string>(
  key: string,
  fallback: T,
  accept: (value: string) => value is T,
): Ref<T> {
  let initial = fallback
  try {
    const stored = localStorage.getItem(PREFIX + key)
    if (stored !== null && accept(stored)) initial = stored
  } catch {
    // Storage can be blocked; the default is fine.
  }
  const value = ref(initial) as Ref<T>
  watch(value, (v) => {
    try {
      localStorage.setItem(PREFIX + key, v)
    } catch {
      // The choice is simply not remembered.
    }
  })
  return value
}
