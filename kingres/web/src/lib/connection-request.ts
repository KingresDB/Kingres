// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A start dialog of a live transfer that finds no connection of its purpose asks the section "Connections to other servers"
// (on the same page) to open its add dialog, so the person does not have to find it.
import { ref } from 'vue'

/** The purpose of the connection that is wanted, or null when nobody asks. The connections section clears it when it has opened the dialog. */
export const connectionRequest = ref<'source' | 'target' | null>(null)
