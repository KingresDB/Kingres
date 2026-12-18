// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The way back from a step reopens the dialog that was left (ReturnBar adds `?resume=<key>` to the page it
// returns to when a draft of a dialog of that page exists). A page that opens such a dialog calls this with the
// key of the dialog; `open` then opens it, once, and the member leaves the address.
import { onMounted, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { RESUME_KEY } from '@/lib/return-to'

export function useResumeDialog(
  key: () => string | readonly string[] | null,
  open: (key: string) => void,
): void {
  const route = useRoute() as ReturnType<typeof useRoute> | undefined
  const router = useRouter() as ReturnType<typeof useRouter> | undefined
  if (!route || !router) return
  const check = (): void => {
    const asked = route.query[RESUME_KEY]
    const mine = key()
    if (typeof asked !== 'string' || mine === null) return
    if (typeof mine === 'string' ? asked !== mine : !mine.includes(asked)) return
    open(asked)
    const { [RESUME_KEY]: _gone, ...rest } = route.query
    void router.replace({ query: rest, hash: route.hash })
  }
  onMounted(check)
  // also when the page knows its object only later (the database is still being read)
  watch([() => route.query[RESUME_KEY], key], check)
}
