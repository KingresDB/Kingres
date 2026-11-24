// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The feature locks of a database for the pages that have actions an extension can lock (contract 0.30.0). `reason(action)` is
// the text to show next to a disabled action, or an empty text when the action is free. A feature set that cannot be read
// (an older server, a failed read) locks nothing: the SQL level is the guard, so the button is a courtesy, never the rule.
import { computed, type MaybeRefOrGetter } from 'vue'
import { useFeatureSet } from '@/api/queries'
import {
  actionLockText,
  actionUnknownText,
  featureLocks,
  unknownFeatures,
  type LockedAction,
} from '@/lib/extensions'

export function useFeatureLocks(database: MaybeRefOrGetter<string>) {
  const set = useFeatureSet(database)
  const locks = computed(() => featureLocks(set.data.value))
  const unknown = computed(() => unknownFeatures(set.data.value))
  const reason = (action: LockedAction): string => actionLockText(set.data.value, action)
  /** Only the "could not be checked" part: for an action that a lock does not stop but an unknown use still does. */
  const unknownReason = (action: LockedAction): string => actionUnknownText(set.data.value, action)
  return { set, locks, unknown, reason, unknownReason }
}
