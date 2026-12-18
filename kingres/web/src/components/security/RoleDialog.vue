<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Create or edit a role: attributes, password, membership of other roles and cluster roles.
// Membership and cluster roles are separate replace-style sub-resources in the API.
import { computed, reactive, ref } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import AppDialog from '../AppDialog.vue'
import FormField from '../FormField.vue'
import ProblemNotice from '../ProblemNotice.vue'
import SafeName from '../SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { keys, useClusterRoles, useRoles } from '@/api/queries'
import type { ClusterRoleName, Role, RoleUpdateRequest } from '@/api/types'
import { compact, firstError, identifier, integerBetween, minLength } from '@/lib/validators'

/** The value of a datetime-local input for a timestamp, read in UTC (seconds, no zone). */
function utcInput(iso: string): string {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? '' : d.toISOString().slice(0, 19)
}
/** A value of a datetime-local input read as UTC, as an exact ISO timestamp. */
function utcIso(value: string): string | null {
  const d = new Date(`${value.length === 16 ? `${value}:00` : value}Z`)
  return Number.isNaN(d.getTime()) ? null : d.toISOString()
}

const props = defineProps<{ role?: Role }>()
const emit = defineEmits<{ close: [] }>()

const client = useQueryClient()
const roles = useRoles()
const clusterRoleInfo = useClusterRoles()
const editing = computed(() => props.role !== undefined)
const r = props.role

const form = reactive({
  name: r?.name ?? '',
  password: '',
  // A ready SCRAM-SHA-256 verifier of a role copied from another PostgreSQL (contract 0.56.0); instead of a password.
  passwordVerifier: '',
  canLogin: r?.canLogin ?? true,
  // A role that logs in with gss, ldap or pam: no password (contract 0.40.0). Only for a new role.
  externalAuth: r?.externalAuth ?? false,
  canCreateDatabase: r?.canCreateDatabase ?? false,
  canCreateRole: r?.canCreateRole ?? false,
  // An emptied number field reads as '' (not a number); it is refused, never sent.
  connectionLimit: (r?.connectionLimit ?? -1) as number | '',
  // Shown and typed in UTC, the zone of the server and of the rest of the panel.
  validUntil: r?.validUntil ? utcInput(r.validUntil) : '',
  memberOf: [...(r?.memberOf ?? [])],
  clusterRoles: [...(r?.clusterRoles ?? [])] as ClusterRoleName[],
})
/** True once the person has changed the date; an untouched date is never sent back. */
const validUntilTouched = ref(false)
const submitted = ref(false)
const busy = ref(false)
const error = ref<unknown>(null)

const verifierShape = /^SCRAM-SHA-256\$[0-9]+:[A-Za-z0-9+/=]+\$[A-Za-z0-9+/=]+:[A-Za-z0-9+/=]+$/

const errors = computed(() =>
  compact({
    passwordVerifier:
      form.passwordVerifier === ''
        ? undefined
        : form.externalAuth && !editing.value
          ? 'A role that is authenticated outside has no password.'
          : form.password !== ''
            ? 'Give a password or a verifier, not both.'
            : verifierShape.test(form.passwordVerifier.trim())
              ? undefined
              : 'Must look like SCRAM-SHA-256$<iterations>:<salt>$<StoredKey>:<ServerKey>; md5 and other formats are refused.',
    connectionLimit: firstError<number | null>(
      typeof form.connectionLimit === 'number' ? form.connectionLimit : null,
      integerBetween('The connection limit', -1, 1_000_000),
    ),
    name: editing.value ? undefined : firstError(form.name, identifier('The name')),
    password:
      form.externalAuth && !editing.value
        ? form.password === ''
          ? undefined
          : 'A role that is authenticated outside has no password.'
        : form.passwordVerifier !== '' && form.password === ''
          ? undefined
          : form.password === '' && editing.value
            ? undefined
            : form.password === '' && !form.canLogin
              ? undefined
              : firstError(form.password, minLength('The password', 8)),
  }),
)
const serverErrors = computed(() => (error.value ? describeProblem(error.value).fieldErrors : {}))
const err = (f: string) => (submitted.value ? errors.value[f] : undefined) ?? serverErrors.value[f]

const sameSet = (a: string[], b: string[]) => a.length === b.length && a.every((x) => b.includes(x))
const otherRoles = computed(() => roles.data.value?.items.filter((x) => x.name !== form.name) ?? [])

async function save(): Promise<void> {
  // Enter in a field comes here as well as the button: a save that is on its way is not sent twice.
  if (busy.value) return
  submitted.value = true
  if (Object.keys(errors.value).length) return
  busy.value = true
  error.value = null
  // The date as typed (UTC) as an exact timestamp; undefined while the person has not touched it.
  const validUntil = form.validUntil ? utcIso(form.validUntil) : null
  const connectionLimit = form.connectionLimit === '' ? -1 : form.connectionLimit
  try {
    if (r) {
      const update: RoleUpdateRequest = {}
      if (form.password) update.password = form.password
      if (form.passwordVerifier) update.passwordVerifier = form.passwordVerifier.trim()
      if (form.canLogin !== r.canLogin) update.canLogin = form.canLogin
      if (form.canCreateDatabase !== r.canCreateDatabase)
        update.canCreateDatabase = form.canCreateDatabase
      if (form.canCreateRole !== r.canCreateRole) update.canCreateRole = form.canCreateRole
      if (connectionLimit !== r.connectionLimit) update.connectionLimit = connectionLimit
      if (validUntilTouched.value && validUntil !== r.validUntil) update.validUntil = validUntil
      if (Object.keys(update).length) await endpoints.updateRole(r.name, update)
      if (!sameSet(form.memberOf, r.memberOf))
        await endpoints.setRoleMemberships(r.name, form.memberOf)
      if (!sameSet(form.clusterRoles, r.clusterRoles))
        await endpoints.setRoleClusterRoles(r.name, form.clusterRoles)
    } else {
      await endpoints.createRole({
        name: form.name,
        ...(form.password ? { password: form.password } : {}),
        ...(form.passwordVerifier ? { passwordVerifier: form.passwordVerifier.trim() } : {}),
        ...(form.externalAuth ? { externalAuth: true } : {}),
        canLogin: form.externalAuth ? true : form.canLogin,
        canCreateDatabase: form.canCreateDatabase,
        canCreateRole: form.canCreateRole,
        connectionLimit,
        validUntil,
        memberOf: form.memberOf,
        clusterRoles: form.clusterRoles,
      })
    }
    await client.invalidateQueries({ queryKey: keys.roles })
    emit('close')
  } catch (e) {
    error.value = e
    // A failed save must not leave the password or the verifier in the open form: it is asked for again.
    form.password = ''
    form.passwordVerifier = ''
    await client.invalidateQueries({ queryKey: keys.roles })
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <AppDialog
    :title="editing ? `Edit role ${role?.name}` : 'Create role'"
    wide
    :persistent="busy"
    @close="emit('close')"
  >
    <form id="role-form" class="stack" novalidate @submit.prevent="save">
      <ProblemNotice v-if="error" :error="error" />
      <fieldset>
        <legend>Account</legend>
        <FormField
          v-if="!editing"
          v-slot="slot"
          label="Name"
          :error="err('name')"
          hint="Lower-case letters, digits and underscore."
          required
        >
          <input
            v-bind="slot"
            v-model="form.name"
            class="input mono"
            autocomplete="off"
            data-autofocus
          />
        </FormField>
        <FormField
          v-slot="slot"
          :label="editing ? 'New password (leave empty to keep)' : 'Password'"
          :error="err('password')"
          hint="At least 8 characters. Never shown again."
        >
          <input
            v-bind="slot"
            v-model="form.password"
            class="input"
            type="password"
            :disabled="form.externalAuth && !editing"
            autocomplete="new-password"
          />
        </FormField>
        <FormField
          v-slot="slot"
          label="Or a SCRAM-SHA-256 verifier (optional)"
          :error="err('passwordVerifier')"
          hint="For a role copied from another PostgreSQL with its password: the value of rolpassword. Stored as it is, never shown again. Not together with a password."
        >
          <input
            v-bind="slot"
            v-model="form.passwordVerifier"
            class="input mono"
            type="password"
            data-testid="password-verifier"
            :disabled="form.externalAuth && !editing"
            autocomplete="off"
          />
        </FormField>
        <label class="check"><input v-model="form.canLogin" type="checkbox" /> Can sign in</label>
        <label v-if="!editing" class="check" data-testid="external-auth"
          ><input v-model="form.externalAuth" type="checkbox" /> Authenticated by an external method
          (gss, ldap or pam): no password is stored, and the role cannot sign in to this
          console</label
        >
        <p v-else-if="role?.externalAuth" class="hint muted" data-testid="external-auth-note">
          Authenticated by an external method. The role has no password and cannot sign in to this
          console.
        </p>
        <label class="check"
          ><input v-model="form.canCreateDatabase" type="checkbox" /> Can create databases</label
        >
        <label class="check"
          ><input v-model="form.canCreateRole" type="checkbox" /> Can create roles</label
        >
        <FormField
          v-slot="slot"
          label="Connection limit"
          hint="-1 means unlimited."
          :error="err('connectionLimit')"
        >
          <input
            v-bind="slot"
            v-model.number="form.connectionLimit"
            class="input num"
            type="number"
            min="-1"
          />
        </FormField>
        <FormField
          v-slot="slot"
          label="Password valid until (UTC, optional)"
          hint="Universal time, as in the rest of the panel. Empty means no expiry."
        >
          <input
            v-bind="slot"
            v-model="form.validUntil"
            class="input"
            type="datetime-local"
            step="1"
            @input="validUntilTouched = true"
          />
        </FormField>
      </fieldset>
      <fieldset>
        <legend>Cluster roles</legend>
        <label v-for="c in clusterRoleInfo.data.value?.items" :key="c.name" class="check">
          <input v-model="form.clusterRoles" type="checkbox" :value="c.name" />
          <span
            ><code><SafeName :value="c.name" kind="text" :max="60" /></code>
            <span class="muted role-description"
              ><SafeName :value="c.description" kind="text" :max="200" /></span
          ></span>
        </label>
        <p v-if="clusterRoleInfo.isPending.value" class="muted">Loading cluster roles...</p>
      </fieldset>
      <fieldset>
        <legend>Member of</legend>
        <p v-if="otherRoles.length === 0" class="muted">No other roles.</p>
        <label v-for="o in otherRoles" :key="o.name" class="check">
          <input v-model="form.memberOf" type="checkbox" :value="o.name" />
          <SafeName :value="o.name" :max="80" />
        </label>
      </fieldset>
    </form>
    <template #footer>
      <button type="button" class="btn" :disabled="busy" @click="emit('close')">Cancel</button>
      <button type="submit" form="role-form" class="btn btn-primary" :disabled="busy">
        {{ editing ? 'Save role' : 'Create role' }}
      </button>
    </template>
  </AppDialog>
</template>

<style scoped>
/* The description of a cluster role is a line of its own, not a continuation of the role name. */
.role-description {
  display: block;
}
</style>
