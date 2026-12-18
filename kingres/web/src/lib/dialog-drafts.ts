// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// What a person typed in a dialog when a link inside it took them to another page. AppDialog closes itself when
// the route changes (the page behind it is inert, a link that left it open would seem to do nothing); without a
// draft, a long form would be lost on the way to a step that must come first. The draft is kept in memory only
// (never sessionStorage or localStorage: a form may hold something private), is dropped at sign-out, and never holds
// a field that looks like a secret. It is saved only when a dialog was closed by navigation, not when the person
// cancelled or the action was sent.
import { ref } from 'vue'

export interface DialogDraft {
  /** the dialog, and the object it is about (`edit-database:orders`) */
  key: string
  /** the words of the dialog, for the notice */
  title: string
  /** the page (path only) the dialog was on, so the way back can reopen it */
  path: string
  values: Record<string, unknown>
}

/** At most this many drafts are kept: the oldest goes first. */
const MAX_DRAFTS = 20

const drafts = new Map<string, DialogDraft>()
/** The keys of the drafts, for a component that shows that one exists. */
export const draftKeys = ref<string[]>([])
const sync = (): void => {
  draftKeys.value = Array.from(drafts.keys())
}

/** A name of a field that holds a secret: never kept. */
const SECRET_NAME =
  /pass(word|phrase|wd)?|secret|token|credential|private|api[-_]?key|access[-_]?key/i

/** The values without anything that looks like a secret, and without what is not plain data (a file, a function). */
export function withoutSecrets(values: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(values)) {
    if (SECRET_NAME.test(k)) continue
    if (typeof v === 'function' || typeof v === 'symbol' || typeof v === 'bigint') continue
    if (v !== null && typeof v === 'object') {
      if (Array.isArray(v)) out[k] = v.map((x) => (isRecord(x) ? withoutSecrets(x) : x))
      else if (isRecord(v)) out[k] = withoutSecrets(v)
      // any other object (File, Blob, Date...) is not kept
      continue
    }
    out[k] = v
  }
  return out
}

function isRecord(v: unknown): v is Record<string, unknown> {
  if (v === null || typeof v !== 'object') return false
  const proto = Object.getPrototypeOf(v)
  return proto === Object.prototype || proto === null
}

export function saveDraft(draft: DialogDraft): void {
  const values = withoutSecrets(draft.values)
  drafts.delete(draft.key)
  drafts.set(draft.key, { ...draft, values })
  while (drafts.size > MAX_DRAFTS) {
    const oldest = drafts.keys().next().value
    if (oldest === undefined) break
    drafts.delete(oldest)
  }
  sync()
}

/** The draft of a dialog, taken out of the store: the dialog that restores it owns it from then on. */
export function takeDraft(key: string): DialogDraft | null {
  const d = drafts.get(key) ?? null
  if (d) {
    drafts.delete(key)
    sync()
  }
  return d
}

export function hasDraft(key: string): boolean {
  return drafts.has(key)
}

export function dropDraft(key: string): void {
  if (drafts.delete(key)) sync()
}

/** The key of a draft left on a page (the path without its query), or null. */
export function draftOnPath(path: string): DialogDraft | null {
  const here = path.split(/[?#]/)[0]
  let found: DialogDraft | null = null
  for (const d of drafts.values()) if (d.path === here) found = d
  return found
}

/** Forgets every draft: at sign-out or when another person signs in. */
export function clearDialogDrafts(): void {
  if (drafts.size === 0) return
  drafts.clear()
  sync()
}
