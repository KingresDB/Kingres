// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Opens the place that a link with a hash names (`/settings#settings-cdc`): the router of the console keeps no scroll
// behaviour, and the sections of a page appear after their data has loaded, so the element is looked for a few times
// and then scrolled into view and given the focus. A remedy of another page (lib/remedies) links here with a hash.
import { onBeforeUnmount, onMounted, watch } from 'vue'
import { useRoute } from 'vue-router'

const TRIES = 30
const WAIT_MS = 100

export function useHashScroll(): void {
  const route = useRoute()
  let timer: ReturnType<typeof setTimeout> | undefined

  function open(hash: string): void {
    if (timer) clearTimeout(timer)
    if (hash.length < 2) return
    let id = hash.slice(1)
    try {
      id = decodeURIComponent(id)
    } catch {
      // keep the text as it is
    }
    let tries = 0
    const look = (): void => {
      const el = document.getElementById(id)
      if (el) {
        el.scrollIntoView?.({ block: 'start' })
        if (el.tabIndex < 0 && !el.hasAttribute('tabindex')) el.setAttribute('tabindex', '-1')
        el.focus({ preventScroll: true })
        return
      }
      if (++tries < TRIES) timer = setTimeout(look, WAIT_MS)
    }
    look()
  }

  onMounted(() => open(route.hash))
  watch(
    () => route.hash,
    (hash) => open(hash),
  )
  onBeforeUnmount(() => {
    if (timer) clearTimeout(timer)
  })
}
