// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Whether the console reached the server over HTTPS. The data transfer (export, import, archives, uploads) is refused by
// the server for a request that did not arrive over TLS (403 `insecure_transport`), so the actions are disabled with the
// reason instead of failing after the click.

let override: boolean | null = null

/** Tests set it; `null` reads the address of the page again. */
export function setConsoleSecure(value: boolean | null): void {
  override = value
}

export function consoleIsSecure(): boolean {
  if (override !== null) return override
  return typeof location !== 'undefined' && location.protocol === 'https:'
}

export const INSECURE_TRANSFER_REASON =
  'Data is transferred only over HTTPS, and this console was opened over HTTP: open it through an https address.'
