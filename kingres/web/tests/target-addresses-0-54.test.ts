// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The addresses of the target of an outgoing transfer as the console reads them (release 0.4.1): the same refusals as the server's, so that a mistake is shown beside
// the field.
import { describe, expect, it } from 'vitest'
import { MAX_TARGET_ADDRESSES, parseTargetAddresses } from '@/lib/targetAddresses'

describe('the addresses of the target', () => {
  it('reads addresses and networks separated by commas, spaces or lines', () => {
    const p = parseTargetAddresses(
      '203.0.113.5, 198.51.100.0/24\n2001:db8:1:2::/64 ::ffff:192.0.2.9',
    )
    expect(p.errors).toEqual([])
    expect(p.addresses).toEqual([
      '203.0.113.5',
      '198.51.100.0/24',
      '2001:db8:1:2::/64',
      '::ffff:192.0.2.9',
    ])
    expect(p.wide).toEqual([])
  })

  it('refuses what the server refuses', () => {
    for (const bad of [
      'all',
      'target.example.org',
      '0.0.0.0',
      '224.0.0.1',
      'ff02::1',
      '10.0.0.0/7',
      '2001::/16',
      '203.0.113.5/33',
      '203.0.113.256',
      '010.0.0.1',
      '1.2.3',
      '2001:db8::1::2',
    ])
      expect(parseTargetAddresses(bad).errors, bad).toHaveLength(1)
  })

  it('names the network to write when host bits are set', () => {
    expect(parseTargetAddresses('198.51.100.5/24').errors[0]).toContain('(198.51.100.0/24)')
    expect(parseTargetAddresses('2001:db8::1/64').errors[0]).toContain('host bits set')
  })

  it('refuses a repeat, and too many entries', () => {
    expect(parseTargetAddresses('203.0.113.5 203.0.113.5/32').errors).toHaveLength(1)
    const many = Array.from({ length: MAX_TARGET_ADDRESSES + 1 }, (_, i) => `203.0.113.${i + 1}`)
    expect(parseTargetAddresses(many.join(' ')).errors).toHaveLength(1)
  })

  it('marks the networks that are wider than a /24 or a /64', () => {
    const p = parseTargetAddresses('203.0.0.0/16 198.51.100.0/24 2001:db8::/48 2001:db8:1:2::/64')
    expect(p.errors).toEqual([])
    expect(p.wide).toEqual(['203.0.0.0/16', '2001:db8::/48'])
  })
})
