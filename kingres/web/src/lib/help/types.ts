// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The shape of the help beside a page. Everything is static text per route (and per tab of a route): the guide does not
// look at what the page shows now. Button, tab and field names are written exactly as the page shows them.
import type { RouteLocationRaw } from 'vue-router'

/** A link to another place of the console (the same route forms the remedies use: page, `query.tab` or a hash). */
export interface HelpLink {
  label: string
  to: RouteLocationRaw
}

/** One thing an operator does on the page: short numbered steps, and where to start it. */
export interface HelpTask {
  title: string
  steps: string[]
  /** Places the task starts from or needs first, shown under the steps. */
  links?: HelpLink[]
}

export interface HelpTerm {
  term: string
  meaning: string
}

/** A document of the user guide (a file under `kingres/docs/guide`), with an optional anchor. */
export interface HelpDoc {
  label: string
  file: string
  anchor?: string
}

/** What a tab (or a section) of a page needs on its own. */
export interface HelpTab {
  title: string
  purpose?: string
  before?: string[]
  tasks?: HelpTask[]
  terms?: HelpTerm[]
}

export interface PageHelp {
  /** What the page is for: two or three plain sentences. */
  purpose: string[]
  /** Prerequisites: a setting that must be on, a role, a state; with what happens when it is missing. */
  before?: string[]
  tasks: HelpTask[]
  terms?: HelpTerm[]
  learnMore?: HelpDoc[]
  /** The id of the tab that is open when the page has no `?tab=` (the page's own default). */
  defaultTab?: string
  /** Help per tab id (the ids of the tabs of the page); the open tab is shown first. */
  tabs?: Record<string, HelpTab>
}

export type HelpMap = Record<string, PageHelp>
