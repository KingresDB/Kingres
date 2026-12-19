// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Where the keyboard focus goes when the element that had it is gone (the "close" of the way back, the button that opened a
// dialog that has since left the page): to the main heading of the page, so that a screen reader says where the person is and
// the next Tab starts from the top of the content; to the main region when the page has no heading yet. Nothing is restyled:
// the heading is focused with tabindex -1, which has no focus ring of its own beyond the browser's.

/** Moves the focus to the main heading of the page (or to the main region). Returns true when something took the focus. */
export function focusMainHeading(root: Document = document): boolean {
  const target =
    root.querySelector<HTMLElement>('#main h1') ?? root.querySelector<HTMLElement>('#main')
  if (!target) return false
  if (!target.hasAttribute('tabindex')) target.setAttribute('tabindex', '-1')
  target.focus({ preventScroll: false })
  return root.activeElement === target
}

/** True when `el` can still take the focus back: it is on the page and not hidden by an inert region. */
export function canRefocus(el: HTMLElement | null): el is HTMLElement {
  return el !== null && el.isConnected && el !== document.body && !el.closest('[inert]')
}
