// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Short messages that confirm what just happened ("Task finished") without moving the page. They go
// away by themselves (an error stays until it is closed) and are announced by a live region. This holds
// no server data, only the texts the console composed itself or the label of a task.
import { ref } from 'vue'
import { defineStore } from 'pinia'
import { registerServerStateReset } from '@/api/server-state'

export type ToastKind = 'ok' | 'info' | 'warn' | 'danger'

export interface Toast {
  id: number
  kind: ToastKind
  message: string
  /** Optional link to where the result can be seen. */
  to?: { name: string }
  toLabel?: string
}

const LIFETIME_MS = 6000
const MAX_SHOWN = 4

export const useToastStore = defineStore('toasts', () => {
  const toasts = ref<Toast[]>([])
  const timers = new Map<number, ReturnType<typeof setTimeout>>()
  let next = 1

  function dismiss(id: number): void {
    const timer = timers.get(id)
    if (timer) clearTimeout(timer)
    timers.delete(id)
    toasts.value = toasts.value.filter((t) => t.id !== id)
  }

  function push(toast: Omit<Toast, 'id'>): number {
    const id = next++
    toasts.value = [...toasts.value, { ...toast, id }].slice(-MAX_SHOWN)
    // An error stays until closed: it says what to do.
    if (toast.kind !== 'danger')
      timers.set(
        id,
        setTimeout(() => dismiss(id), LIFETIME_MS),
      )
    return id
  }

  function clear(): void {
    for (const timer of timers.values()) clearTimeout(timer)
    timers.clear()
    toasts.value = []
  }

  // A toast can name a task, a server or a database: it must not outlive the session that saw it.
  registerServerStateReset(clear)

  return { toasts, push, dismiss, clear }
})
