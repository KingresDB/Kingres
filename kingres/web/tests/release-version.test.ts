// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
import { describe, expect, it } from 'vitest'
import { compareRelease, isNewerForSomeServer, releaseNumbers } from '@/lib/release-version'

describe('release versions', () => {
  it('read three numbers and ignore a packaging revision', () => {
    expect(releaseNumbers('0.56.0')).toEqual([0, 56, 0])
    expect(releaseNumbers('0.56.0-1')).toEqual([0, 56, 0])
    expect(releaseNumbers('1.2.3+deb12u1')).toEqual([1, 2, 3])
    expect(releaseNumbers('v0.3.0')).toEqual([0, 3, 0])
    expect(releaseNumbers('0.3')).toBeNull()
    expect(releaseNumbers('latest')).toBeNull()
  })
  it('compare by number, not by text', () => {
    expect(compareRelease('0.10.0', '0.9.0')).toBe(1)
    expect(compareRelease('0.9.0-2', '0.9.0')).toBe(0)
    expect(compareRelease('0.2.0', '0.10.0')).toBe(-1)
    expect(compareRelease('x', '0.1.0')).toBeNull()
  })
  it('call a release newer only when some server runs an older one, and keep it when it cannot tell', () => {
    expect(isNewerForSomeServer('0.3.0', ['0.3.0', '0.3.0-1'])).toBe(false)
    expect(isNewerForSomeServer('0.3.0', ['0.4.0'])).toBe(false)
    expect(isNewerForSomeServer('0.3.0', ['0.3.0', '0.2.9'])).toBe(true)
    expect(isNewerForSomeServer('0.3.0', ['weird'])).toBe(true)
    expect(isNewerForSomeServer('0.3.0', [])).toBe(true)
  })
})
