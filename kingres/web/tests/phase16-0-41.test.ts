// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Contract 0.41.0 (phase 16): the options of the rules of the new authentication methods, the package state of the servers, the words of the
// confirmation of a language, and the pages that show them.
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import {
  describeRule,
  diffRules,
  formatOptions,
  hasOptions,
  isExternalMethod,
  parseOptions,
} from '@/lib/network-rules'
import {
  PUBLIC_USAGE_TEXT,
  UNTRUSTED_LANGUAGE_TEXT,
  describePackages,
  describeServerFile,
  languageText,
} from '@/lib/packages'
import { ALERT_KIND_LABEL } from '@/lib/status'
import { operations } from '@/api/operations.generated'
import type { NetworkAccessRule } from '@/api/types'
import { renderApp } from './helpers'

const rule = (over: Partial<NetworkAccessRule> = {}): NetworkAccessRule => ({
  type: 'hostssl',
  databases: ['all'],
  users: ['all'],
  address: '10.0.0.0/24',
  method: 'scram-sha-256',
  comment: null,
  ...over,
})

describe('the options of a rule', () => {
  it('knows which methods carry options and which authenticate outside', () => {
    expect(hasOptions('gss') && hasOptions('ldap')).toBe(true)
    expect(hasOptions('pam') || hasOptions('cert') || hasOptions('scram-sha-256')).toBe(false)
    expect(['gss', 'ldap', 'pam'].every(isExternalMethod)).toBe(true)
    expect(isExternalMethod('cert') || isExternalMethod('reject')).toBe(false)
  })

  it('reads one JSON object and nothing else', () => {
    expect(parseOptions('')).toEqual({ ok: true, value: undefined })
    expect(parseOptions('   ')).toEqual({ ok: true, value: undefined })
    expect(parseOptions('{"includeRealm": false, "krbRealm": "EXAMPLE.ORG"}')).toEqual({
      ok: true,
      value: { includeRealm: false, krbRealm: 'EXAMPLE.ORG' },
    })
    for (const bad of ['{', '[1]', '"x"', '12', 'null', "{'a': 1}"]) {
      expect(parseOptions(bad).ok, bad).toBe(false)
    }
  })

  it('writes the options as compact text, empty for none', () => {
    expect(formatOptions(undefined)).toBe('')
    expect(formatOptions({})).toBe('')
    expect(formatOptions({ servers: ['ldap.example.org'], prefix: 'uid=' })).toBe(
      '{"servers":["ldap.example.org"],"prefix":"uid="}',
    )
  })

  it('shows the options in the description of a rule and counts a change of them in the review', () => {
    const a = rule({ method: 'gss', type: 'hostgssenc', options: { krbRealm: 'A.ORG' } })
    const b = rule({ method: 'gss', type: 'hostgssenc', options: { krbRealm: 'B.ORG' } })
    expect(describeRule(a)).toContain('{"krbRealm":"A.ORG"}')
    expect(describeRule(rule())).not.toContain('{')
    const d = diffRules([a], [b])
    expect(d.changed).toHaveLength(1)
    expect(diffRules([a], [{ ...a }]).changed).toHaveLength(0)
    // a rule with options that is the same except for them is not "the same rule"
    expect(
      diffRules([rule({ method: 'ldap' })], [rule({ method: 'ldap', options: { port: 636 } })])
        .changed,
    ).toHaveLength(1)
  })
})

describe('the words of the package state', () => {
  it('has words for every state of the keytab and of the PAM file, and shows an unknown state as it is', () => {
    for (const st of [
      'ok',
      'missing',
      'notReadable',
      'wrongOwner',
      'tooOpen',
      'empty',
      'unknown',
    ]) {
      expect(describeServerFile('keytab', { state: st as never })).not.toBe(st)
    }
    for (const st of ['default', 'modified', 'missing', 'unreadable', 'unknown']) {
      expect(describeServerFile('pam', { state: st as never })).not.toBe(st)
    }
    expect(describeServerFile('keytab', { state: 'newer-state' as never })).toBe('newer-state')
    expect(describePackages([])).toBe('none')
    expect(describePackages([{ name: 'plpython', version: '0.3.0+pg18-1' }])).toBe(
      'plpython 0.3.0+pg18-1',
    )
  })

  it('has the text of each kind of language and none for another identifier', () => {
    expect(languageText('untrusted-language-v1')).toBe(UNTRUSTED_LANGUAGE_TEXT)
    expect(languageText('public-usage-language-v1')).toBe(PUBLIC_USAGE_TEXT)
    expect(languageText(null)).toBeNull()
    expect(languageText('something-else')).toBeNull()
    // the owner decision R-P16-2: the power is told in plain words
    expect(UNTRUSTED_LANGUAGE_TEXT).toMatch(/service user/)
    expect(UNTRUSTED_LANGUAGE_TEXT).toMatch(/certificate authority/)
    expect(UNTRUSTED_LANGUAGE_TEXT).toMatch(/ledger signing keys/)
  })

  it('has a title for every alert kind of the revision', () => {
    for (const k of [
      'packageSetDiffers',
      'authMethodUnavailable',
      'kerberosKeytabMissing',
      'ldapBindSecretStale',
      'ldapTlsUnverified',
      'serverFactsUnreadable',
    ]) {
      expect(ALERT_KIND_LABEL[k as keyof typeof ALERT_KIND_LABEL], k).toBeTruthy()
    }
  })

  it('has the operation in the generated table', () => {
    expect(operations.getServerPackages).toEqual({
      role: 'kingres_readonly',
      method: 'GET',
      path: '/servers/packages',
    })
  })
})

describe('the Servers page', () => {
  it('shows the packages and the state of the keytab of every server', async () => {
    await renderApp('/servers')
    const card = within(await screen.findByTestId('server-packages'))
    const rows = await card.findAllByRole('row')
    const tr = rows.find((r) => r.textContent?.includes('10.0.0.11')) as HTMLElement
    const row = within(tr)
    expect(row.getByText('not placed on this server')).toBeInTheDocument() // the keytab of the mock
    expect(row.getByText('default (denies every login)')).toBeInTheDocument()
    expect(card.queryByTestId('packages-differ')).toBeNull()
  })
})
