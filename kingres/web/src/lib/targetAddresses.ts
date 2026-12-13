// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The addresses of the target of an outgoing live transfer (contract 0.54.0, release 0.4.1): the console reads them as the server does, so that a mistake is shown
// beside the field and not as a refusal of the request. The server decides: it checks again and canonicalises. An address is an IPv4 or IPv6 address or a network in
// CIDR notation; a network with host bits set is refused, as in the network rules.

/** The most addresses that one transfer may name. */
export const MAX_TARGET_ADDRESSES = 16

export interface ParsedAddresses {
  /** The entries in the order written, without the ones that are refused. */
  addresses: string[]
  /** One sentence per refused entry. */
  errors: string[]
  /** The entries that are wider than /24 (IPv4) or /64 (IPv6): the request has to acknowledge wide_target_network. */
  wide: string[]
}

interface Net {
  v6: boolean
  value: bigint
  bits: number
}

function parseV4(s: string): bigint | null {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s)
  if (!m) return null
  let v = 0n
  for (const part of m.slice(1)) {
    if (part.length > 1 && part.startsWith('0')) return null
    const n = Number(part)
    if (n > 255) return null
    v = (v << 8n) | BigInt(n)
  }
  return v
}

function parseV6(s: string): bigint | null {
  if (!/^[0-9a-fA-F:.]+$/.test(s) || s.includes(':::')) return null
  let text = s
  const dot = text.lastIndexOf('.')
  if (dot >= 0) {
    const colon = text.lastIndexOf(':')
    const v4 = parseV4(text.slice(colon + 1))
    if (v4 === null) return null
    text = `${text.slice(0, colon + 1)}${(v4 >> 16n).toString(16)}:${(v4 & 0xffffn).toString(16)}`
  }
  const halves = text.split('::')
  if (halves.length > 2) return null
  const groups = (h: string) => (h === '' ? [] : h.split(':'))
  const head = groups(halves[0]!)
  const tail = halves.length === 2 ? groups(halves[1]!) : []
  const fill = 8 - head.length - tail.length
  if (halves.length === 1 ? fill !== 0 : fill < 1) return null
  const all = [...head, ...Array<string>(halves.length === 2 ? fill : 0).fill('0'), ...tail]
  let v = 0n
  for (const g of all) {
    if (!/^[0-9a-fA-F]{1,4}$/.test(g)) return null
    v = (v << 16n) | BigInt(parseInt(g, 16))
  }
  return v
}

function parseNet(entry: string): Net | string {
  const slash = entry.indexOf('/')
  const host = slash >= 0 ? entry.slice(0, slash) : entry
  const v4 = host.includes(':') ? null : parseV4(host)
  const v6 = host.includes(':') ? parseV6(host) : null
  if (v4 === null && v6 === null) return 'is not an address or a network in CIDR notation'
  const v6net = v4 === null
  const width = v6net ? 128 : 32
  let bits = width
  if (slash >= 0) {
    const b = entry.slice(slash + 1)
    if (!/^\d{1,3}$/.test(b) || (b.length > 1 && b.startsWith('0')))
      return 'has a prefix length that is not a number'
    bits = Number(b)
    if (bits > width) return `has a prefix length above ${width}`
  }
  return { v6: v6net, value: (v6net ? v6 : v4) as bigint, bits }
}

/** Reads the text of the field: entries separated by commas, spaces or lines. */
export function parseTargetAddresses(text: string): ParsedAddresses {
  const out: ParsedAddresses = { addresses: [], errors: [], wide: [] }
  const entries = text.split(/[\s,]+/).filter((e) => e !== '')
  if (entries.length > MAX_TARGET_ADDRESSES)
    out.errors.push(`At most ${MAX_TARGET_ADDRESSES} addresses.`)
  const seen = new Set<string>()
  for (const e of entries.slice(0, MAX_TARGET_ADDRESSES)) {
    const n = parseNet(e)
    if (typeof n === 'string') {
      out.errors.push(`${e} ${n}.`)
      continue
    }
    const width = n.v6 ? 128 : 32
    const hostMask = (1n << BigInt(width - n.bits)) - 1n
    if (
      n.value === 0n ||
      (!n.v6 && n.value >> 28n === 0xen) ||
      (n.v6 && n.value >> 120n === 0xffn)
    ) {
      out.errors.push(`${e} is an unspecified or multicast address.`)
    } else if (n.bits < (n.v6 ? 32 : 8)) {
      out.errors.push(`${e} is too wide: at least /${n.v6 ? 32 : 8}.`)
    } else if ((n.value & hostMask) !== 0n) {
      out.errors.push(
        n.v6
          ? `${e} has host bits set: write the network.`
          : `${e} has host bits set: write the network (${v4Text(n.value & ~hostMask)}/${n.bits}).`,
      )
    } else if (seen.has(`${n.v6}:${n.value}:${n.bits}`)) {
      out.errors.push(`${e} is listed twice.`)
    } else {
      seen.add(`${n.v6}:${n.value}:${n.bits}`)
      out.addresses.push(e)
      if (n.bits < (n.v6 ? 64 : 24)) out.wide.push(e)
    }
  }
  return out
}

function v4Text(v: bigint): string {
  return [24n, 16n, 8n, 0n].map((s) => String((v >> s) & 0xffn)).join('.')
}
