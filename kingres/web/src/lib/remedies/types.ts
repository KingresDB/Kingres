// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A remedy is the step that must be done before an action can work: where it is done (a route that opens the
// right page, tab or section) and the operation that does it, so the console offers the step right where the
// action was refused and only to a role that may take it; a lower role is told which role takes it.
// A step that is small (one switch) or already has a dialog can also be taken in place (`fix`, RemedyAction).
import type { RouteLocationRaw } from 'vue-router'
import type { OperationId } from '@/api/roles'

/** A step that is one switch of a setting: it is taken where the action was refused, after a confirmation. */
export interface SettingFix {
  kind: 'setting'
  id: 'dataTransfer' | 'cdc' | 'liveTransfer' | 'cloneSnapshot' | 'warmup'
  /** For `cloneSnapshot`: which of the three switches; without it the person chooses in the dialog. */
  part?: 'clone' | 'databaseSnapshots' | 'tableSnapshots'
}
/** A step that needs several answers: the dialog the page of the step already has is opened over the current page. */
export interface DialogFix {
  kind: 'dialog'
  id: 'enableBackup'
}
export type RemedyFix = SettingFix | DialogFix

export interface Remedy {
  /** The words of the link: the step, as a verb ("Turn on change data capture"). */
  label: string
  /** Where the step is done: a page, with `query.tab` or a hash that opens the right place. */
  to: RouteLocationRaw
  /** The operation that takes the step: the link is offered only to a role that may call it. */
  op: OperationId
  /**
   * Optional: the step can be taken right where the action was refused (RemedyAction), with a confirmation that says
   * what changes. `to` stays as the second way (the page of the step); a role that may not take the step sees who can.
   */
  fix?: RemedyFix
}

/** Remedies keyed by the problem code of the refusal (the closed list of the contract). */
export type RemedyMap = Partial<Record<string, Remedy>>
