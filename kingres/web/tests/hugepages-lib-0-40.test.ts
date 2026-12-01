// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The command of the root script for the huge pages (contract 0.40.0, a placeholder number, phase 20): built only from a whole number of the report.
import { describe, expect, it } from 'vitest'
import { HUGE_PAGES_SCRIPT, reserveCommand, reservePages } from '@/lib/hugepages'
import type { components } from '@/api/schema'

type Info = components['schemas']['HugePagesInfo']

function info(recommended: string, key = 'vm.nr_hugepages'): Info {
  return { recommendations: [{ key, current: '0', recommended, text: 'x' }] }
}

describe('the command of the root script', () => {
  it('is built from a whole number', () => {
    expect(reservePages(info('1031'))).toBe(1031)
    expect(reserveCommand(info('1031'))).toBe(`${HUGE_PAGES_SCRIPT} reserve --pages 1031`)
  })

  it('is never built from text that a server sent', () => {
    for (const bad of [
      '1031; rm -rf /',
      '$(id)',
      '10 31',
      '-5',
      '0',
      '',
      '1e3',
      '1031\n',
      '1234567890',
    ]) {
      expect(reserveCommand(info(bad)), bad).toBeNull()
    }
  })

  it('needs the recommendation for the pages', () => {
    expect(reserveCommand(info('1031', 'vm.swappiness'))).toBeNull()
    expect(reserveCommand({})).toBeNull()
  })
})
