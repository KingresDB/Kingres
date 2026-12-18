// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// What a person typed in a dialog when a link inside it took them to another page. AppDialog closes itself when
// the route changes (the page behind it is inert, a link that left it open would seem to do nothing); without a
// draft, a long form would be lost on the way to a step that must come first. The draft is kept in memory only
// (never sessionStorage or localStorage: a form may hold something private), is dropped at sign-out, is forgotten after
// DRAFT_MAX_AGE_MS, and never holds a field that looks like a secret or an acknowledgement (consent to data loss, to fewer
// copies, to no encryption...): those are asked again every time the dialog opens, because the consent was given against
// a preview or a warning that the step the person left for may have changed. It is saved only when a dialog was closed by
// navigation, not when the person cancelled or the action was sent.
import { ref } from 'vue'

export interface DialogDraft {
  /** the dialog, and the object it is about (`edit-database:orders`) */
  key: string
  /** the words of the dialog, for the notice */
  title: string
  /** the page (path only) the dialog was on, so the way back can reopen it */
  path: string
  /** the tab (`?tab=`) of the page the dialog was on, or 'default': two dialogs of one path on different tabs stay apart */
  tab?: string
  /** when it was saved (milliseconds); set by saveDraft */
  savedAt?: number
  values: Record<string, unknown>
}

/** At most this many drafts are kept: the oldest goes first. */
const MAX_DRAFTS = 20
/** A draft older than this is forgotten: the way back is meant for a step done at once, not for hours later. */
export const DRAFT_MAX_AGE_MS = 30 * 60 * 1000

/** False after an explicit sign-out until someone signs in: a dialog that unmounts then must not leave a draft behind. */
let accepting = true
export function stopDrafts(): void {
  accepting = false
}
export function startDrafts(): void {
  accepting = true
}
const fresh = (d: DialogDraft): boolean => Date.now() - (d.savedAt ?? 0) <= DRAFT_MAX_AGE_MS

const drafts = new Map<string, DialogDraft>()
/** The keys of the drafts, for a component that shows that one exists. */
export const draftKeys = ref<string[]>([])
const sync = (): void => {
  draftKeys.value = Array.from(drafts.keys())
}

/** A name of a field that holds a secret: never kept. */
const SECRET_NAME =
  /pass(word|phrase|wd)?|secret|token|credential|private|api[-_]?key|access[-_]?key/i

/**
 * A name of a field that is an acknowledgement or consent (`ackNoEncryption`, `acknowledgeLocalData`, `acceptFewerReplicas`,
 * `confirmed`...): by its first word, or by a word inside a camel-case name. Never kept, so that a future dialog cannot forget it.
 */
const ACK_NAME =
  /^(ack|acknowledge|accept|confirm|agree|consent)|[a-z0-9_](Ack|Acknowledge|Accept|Confirm|Agree|Consent)/

/** Fields that are a consent, a destructive choice or a one-way switch (sharding cannot be turned off again) without being named like one. */
const NEVER_KEPT = new Set(['removeWhenDone', 'allowDataLoss', 'enableSharding'])

/** True for a field named like a secret. */
export function isSecretName(name: string): boolean {
  return SECRET_NAME.test(name)
}

/** True for a field that a draft never holds: a secret, an acknowledgement, or a name on the explicit list. */
export function neverKept(name: string): boolean {
  return SECRET_NAME.test(name) || ACK_NAME.test(name) || NEVER_KEPT.has(name)
}

/** The values without anything that looks like a secret, and without what is not plain data (a file, a function). */
export function withoutSecrets(values: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  for (const [k, v] of Object.entries(values)) {
    if (neverKept(k)) continue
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
  if (!accepting) return
  const values = withoutSecrets(draft.values)
  drafts.delete(draft.key)
  drafts.set(draft.key, { ...draft, values, savedAt: Date.now() })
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
  return d && fresh(d) ? d : null
}

export function hasDraft(key: string): boolean {
  const d = drafts.get(key)
  return d !== undefined && fresh(d)
}

export function dropDraft(key: string): void {
  if (drafts.delete(key)) sync()
}

/**
 * The draft left on a page (a path, with its `?tab=` when it has one), or null. A draft saved on another tab of the path
 * does not match; a draft that is too old is dropped here.
 */
export function draftOnPath(path: string): DialogDraft | null {
  const [pathPart = '', query = ''] = (path.split('#')[0] ?? '').split('?', 2)
  const tab = new URLSearchParams(query).get('tab') ?? 'default'
  let found: DialogDraft | null = null
  for (const [k, d] of Array.from(drafts)) {
    if (!fresh(d)) {
      drafts.delete(k)
      sync()
      continue
    }
    if (d.path !== pathPart) continue
    // a dialog on the default tab (no `?tab=`) is on tab 'default'; a draft made by hand without a tab matches any
    if (d.tab !== undefined && d.tab !== tab) continue
    found = d
  }
  return found
}

/** Forgets every draft: at sign-out or when another person signs in. */
export function clearDialogDrafts(): void {
  if (drafts.size === 0) return
  drafts.clear()
  sync()
}
