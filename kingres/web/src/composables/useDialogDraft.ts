// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Keeps the form of a dialog when a link inside it takes the person to another page (lib/dialog-drafts.ts), and
// puts it back when they open the same dialog again. Call it right after the form is made, before any watcher
// that reacts to the form: the draft is applied at once, so those watchers see the restored values as the start.
import { onBeforeUnmount, ref, type Ref } from 'vue'
import { useRoute } from 'vue-router'
import {
  dropDraft,
  isSecretName,
  neverKept,
  saveDraft,
  takeDraft,
  withoutSecrets,
} from '@/lib/dialog-drafts'
import { withoutReturn } from '@/lib/return-to'

export interface DialogDraftHandle {
  /** True while the form shows what the person typed before they left. */
  restored: Ref<boolean>
  /** Puts the form back to how it started and forgets the draft. */
  discard: () => void
  /** Takes the form as it is now as the start (what the dialog fills in by itself, such as the defaults the server gave): only a change after it is kept. */
  rebase: () => void
  /** Wraps the call that sends the form: once it was sent, leaving the dialog keeps nothing. */
  guard: <A extends unknown[], R>(run: (...args: A) => Promise<R>) => (...args: A) => Promise<R>
}

/**
 * A handle that keeps nothing: for a dialog that no page can reopen on the way back (the create-database dialog of the
 * guide of a mirror, whose own state is lost with the page), so it never leaves a draft that would be restored later.
 */
export function noDialogDraft(): DialogDraftHandle {
  return {
    restored: ref(false),
    discard: () => undefined,
    rebase: () => undefined,
    guard: (run) => run,
  }
}

const copy = <T>(v: T): T => JSON.parse(JSON.stringify(v ?? null)) as T

/**
 * @param key   the dialog and the object it is about, such as `edit-database:orders`
 * @param title the words of the dialog
 * @param form  the reactive form; fields in `skip`, any field named like a secret and any acknowledgement or consent (lib/dialog-drafts.ts, neverKept) are never kept
 */
export function useDialogDraft<T extends object>(
  key: string,
  title: string,
  form: T,
  skip: readonly string[] = [],
): DialogDraftHandle {
  const route = useRoute() as ReturnType<typeof useRoute> | undefined
  const plain = (): Record<string, unknown> => {
    const all = { ...(form as Record<string, unknown>) }
    for (const k of skip) delete all[k]
    return withoutSecrets(copy(all))
  }
  // What counts as "the person changed something": every field except a secret. An acknowledgement that was ticked counts
  // (the dialog is reopened on the way back) although it is never kept (the box is asked again).
  const touched = (): string => {
    const all = { ...(form as Record<string, unknown>) }
    for (const k of skip) delete all[k]
    for (const k of Object.keys(all)) if (isSecretName(k)) delete all[k]
    return JSON.stringify(copy(all))
  }
  let initialTouched = touched()
  let initial = plain()
  const restored = ref(false)
  let sent = false

  const found = takeDraft(key)

  if (found) {
    const target = form as Record<string, unknown>
    for (const [k, v] of Object.entries(found.values)) {
      if (k in initial && !neverKept(k)) target[k] = copy(v)
    }
    restored.value = true
  }

  function discard(): void {
    const target = form as Record<string, unknown>
    for (const [k, v] of Object.entries(initial)) target[k] = copy(v)
    restored.value = false
    dropDraft(key)
  }

  // Where the dialog was opened. AppDialog closes itself when the path, the hash or the tab changes, and the page that owns it
  // goes away with a change of path: either way the dialog is gone because the person went somewhere, which is told by the route
  // having moved when it unmounts (a cancel or a send leaves the route where it was).
  const opened = { path: route?.path, hash: route?.hash, tab: route?.query.tab }
  const leftPath = (route ? withoutReturn(route.fullPath) : '').split(/[?#]/)[0] ?? ''

  onBeforeUnmount(() => {
    // a route with nothing matched is the router being taken down with the app, not a person going somewhere
    if (sent || !route || route.matched.length === 0) return
    if (route.path === opened.path && route.hash === opened.hash && route.query.tab === opened.tab)
      return
    const now = plain()
    if (touched() === initialTouched) return
    saveDraft({
      key,
      title,
      path: leftPath,
      ...(typeof opened.tab === 'string' ? { tab: opened.tab } : {}),
      values: now,
    })
  })

  return {
    restored,
    discard,
    rebase: () => {
      initial = plain()
      initialTouched = touched()
    },
    guard:
      (run) =>
      async (...args) => {
        sent = true
        try {
          return await run(...args)
        } catch (e) {
          sent = false
          throw e
        }
      },
  }
}
