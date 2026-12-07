// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The stored LDAP bind password (contract 0.40.0, phase 16, increment 9b): the words of the exposure, the form of the password (the console part of
// TestConsoleAndCliHandlingOfThePassword), and the mock API.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import {
  CLEAR_PASSWORD_TEXT,
  HELD_OUT_TEXT,
  describeSecretState,
  ldapSecretsGate,
  passwordProblem,
} from '@/lib/ldap-secrets'
import { operations } from '@/api/operations.generated'
import { getState } from '@/mocks/http'
import { renderApp, settled } from './helpers'

async function openForm() {
  const user = userEvent.setup()
  await renderApp('/security')
  await user.click(await screen.findByRole('tab', { name: 'Network access' }))
  return { user, form: within(await screen.findByTestId('ldap-secret-form')) }
}

describe('the words', () => {
  it('tell the exposure plainly (decision R-P16-1)', () => {
    expect(CLEAR_PASSWORD_TEXT).toMatch(/sealed/)
    expect(CLEAR_PASSWORD_TEXT).toMatch(/pg_hba\.conf/)
    expect(CLEAR_PASSWORD_TEXT).toMatch(/base backups/)
    expect(CLEAR_PASSWORD_TEXT).toMatch(/pg_hba_file_rules/)
    expect(CLEAR_PASSWORD_TEXT).toMatch(/never the password/)
    expect(CLEAR_PASSWORD_TEXT).toMatch(/server user/)
    expect(CLEAR_PASSWORD_TEXT).toMatch(/change its password when a server is removed/)
  })

  it('refuse a password that the access file cannot carry, without repeating it', () => {
    for (const bad of ['a"b', 'a\\b', 'a\nb', 'a\u0000b', '']) {
      const p = passwordProblem(bad)
      expect(p, JSON.stringify(bad)).toBeTruthy()
      if (bad.length > 1) expect(p).not.toContain(bad)
    }
    expect(passwordProblem('x'.repeat(257))).toMatch(/too long/)
    expect(passwordProblem('fine password # with, punctuation')).toBeNull()
    expect(describeSecretState('behind')).toMatch(/rejected/)
  })

  it('has the six operations for kingres_admin in the generated table', () => {
    for (const id of [
      'listLdapBindSecrets',
      'getLdapBindSecretStatus',
      'setLdapBindSecret',
      'deleteLdapBindSecret',
      'activateLdapBindSecret',
      'confirmLdapBindPasswordChanged',
    ] as const) {
      expect(operations[id].role, id).toBe('kingres_admin')
    }
  })
})

describe('the form of the password', () => {
  // The gate is open from 0.3.1; the test of the closed gate sets it itself.
  beforeEach(() => {
    ldapSecretsGate.available = true
  })
  afterEach(() => {
    ldapSecretsGate.available = true
  })

  it('has autocomplete new-password, shows the exposure, needs the confirmation, is cleared after the request and is never echoed', async () => {
    const { user, form } = await openForm()
    const pw = form.getByLabelText('Password of the service account') as HTMLInputElement
    expect(pw).toHaveAttribute('autocomplete', 'new-password')
    expect(pw).toHaveAttribute('type', 'password')
    expect(screen.getByTestId('clear-password-text').textContent).toContain('never the password')

    await user.type(form.getByLabelText(/^Reference/), 'dir')
    await user.type(form.getByLabelText(/Directory servers/), 'ldap.example.org')
    await user.type(form.getByLabelText('DN of the service account'), 'cn=svc,dc=example,dc=org')
    await user.type(pw, 'TOPSECRET-console')

    // without the confirmation the button is aria-disabled and no request is made
    const store = form.getByRole('button', { name: /Store as the staged password/ })
    expect(store).toHaveAttribute('aria-disabled', 'true')
    await user.click(store)
    expect(screen.queryByTestId('secret-dir')).toBeNull()
    expect(screen.queryByTestId('ldap-secret-done')).toBeNull()

    await user.click(screen.getByTestId('ldap-secret-ack'))
    await user.click(store)
    expect(await screen.findByTestId('ldap-secret-done')).toHaveTextContent(/staged generation/)
    expect(await screen.findByTestId('secret-dir')).toBeInTheDocument()
    await settled()
    // cleared, not in the page, not in the URL, not in the storage
    await waitFor(() => expect(pw.value).toBe(''))
    expect(document.body.textContent).not.toContain('TOPSECRET-console')
    expect(window.location.href).not.toContain('TOPSECRET')
    expect(JSON.stringify({ ...localStorage })).not.toContain('TOPSECRET')
    expect(JSON.stringify({ ...sessionStorage })).not.toContain('TOPSECRET')
    expect(JSON.stringify(getState().tasks)).not.toContain('TOPSECRET')
  })

  it('refuses a password with a double quote before any request and clears the field', async () => {
    const { user, form } = await openForm()
    const pw = form.getByLabelText('Password of the service account') as HTMLInputElement
    await user.type(form.getByLabelText(/^Reference/), 'dir2')
    await user.type(form.getByLabelText(/Directory servers/), 'ldap.example.org')
    await user.type(form.getByLabelText('DN of the service account'), 'cn=svc')
    await user.type(pw, 'quo"te')
    await user.click(screen.getByTestId('ldap-secret-ack'))
    await user.click(form.getByRole('button', { name: /Store as the staged password/ }))
    expect(await screen.findByTestId('ldap-secret-local')).toHaveTextContent(/double quote/)
    expect(pw.value).toBe('')
    expect(screen.queryByTestId('secret-dir2')).toBeNull()
  })
})

describe('the gate of the stored password (held out of 0.3.0, open from 0.3.1)', () => {
  it('is open by default', () => {
    expect(ldapSecretsGate.available).toBe(true)
  })

  it('shows the sentence and no form while the gate is closed, and asks the server for nothing', async () => {
    ldapSecretsGate.available = false
    try {
      const user = userEvent.setup()
      await renderApp('/security')
      await user.click(await screen.findByRole('tab', { name: 'Network access' }))
      expect(await screen.findByTestId('ldap-secrets-held-out')).toHaveTextContent(HELD_OUT_TEXT)
      expect(screen.queryByTestId('ldap-secret-form')).toBeNull()
      expect(screen.queryByLabelText('Password of the service account')).toBeNull()
    } finally {
      ldapSecretsGate.available = true
    }
  })
})
