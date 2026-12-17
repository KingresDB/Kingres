// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Checks the body and the query of a mock request against the contract, so a console that sends what the
// real server refuses fails in the tests and in the dev mock. The schemas are generated from
// kingres/api/openapi.yaml (`request-schemas.generated.ts`); this is a small validator for the part of
// JSON Schema the contract uses. It reports every mistake it finds, as the server does.
import { requestSchemas, schemaDefs } from './request-schemas.generated'

/** Tests that need a request the contract refuses (to see how the console reads a refusal) turn this off. */
export const requestValidation = { enabled: true }

export interface Issue {
  field: string
  message: string
  code: string
}

type Schema = {
  $ref?: string
  type?: string | string[]
  enum?: unknown[]
  const?: unknown
  properties?: Record<string, Schema>
  required?: string[]
  additionalProperties?: boolean | Schema
  items?: Schema
  minLength?: number
  maxLength?: number
  minimum?: number
  maximum?: number
  exclusiveMinimum?: number
  exclusiveMaximum?: number
  minItems?: number
  maxItems?: number
  uniqueItems?: boolean
  minProperties?: number
  maxProperties?: number
  pattern?: string
  nullable?: boolean
  oneOf?: Schema[]
  anyOf?: Schema[]
  allOf?: Schema[]
  not?: Schema
}

interface OperationSchemas {
  body?: Schema
  bodyRequired?: boolean
  query?: { name: string; required?: boolean; schema: Schema }[]
}

const defs = schemaDefs as Record<string, Schema>
const ops = requestSchemas as Record<string, OperationSchemas>
const patterns = new Map<string, RegExp | null>()

function regex(pattern: string): RegExp | null {
  let re = patterns.get(pattern)
  if (re === undefined) {
    try {
      re = new RegExp(pattern, 'u')
    } catch {
      re = null // a pattern of another regex flavor: not checked
    }
    patterns.set(pattern, re)
  }
  return re
}

const esc = (key: string): string => key.replace(/~/g, '~0').replace(/\//g, '~1')

function typeOf(value: unknown): string {
  if (value === null) return 'null'
  if (Array.isArray(value)) return 'array'
  return typeof value
}

function matchesType(value: unknown, type: string): boolean {
  switch (type) {
    case 'integer':
      return typeof value === 'number' && Number.isInteger(value)
    case 'number':
      return typeof value === 'number' && Number.isFinite(value)
    default:
      return typeOf(value) === type
  }
}

const same = (a: unknown, b: unknown): boolean => JSON.stringify(a) === JSON.stringify(b)

function resolve(schema: Schema): Schema {
  if (!schema.$ref) return schema
  const target = defs[schema.$ref]
  if (!target) throw new Error(`The mock validator has no schema ${schema.$ref}.`)
  return target
}

function mergeObjects(branches: Schema[]): Schema | null {
  const properties: Record<string, Schema> = {}
  const required: string[] = []
  let closed = false
  for (const b of branches) {
    const r = resolve(b)
    if (r.allOf) {
      const inner = mergeObjects(r.allOf)
      if (!inner) return null
      Object.assign(properties, inner.properties)
      required.push(...(inner.required ?? []))
      closed ||= inner.additionalProperties === false
      continue
    }
    if (r.type !== 'object' && !r.properties) return null
    Object.assign(properties, r.properties)
    required.push(...(r.required ?? []))
    closed ||= r.additionalProperties === false
  }
  return {
    type: 'object',
    properties,
    required,
    ...(closed ? { additionalProperties: false } : {}),
  }
}

/** Validates `value` against `schema`; appends what is wrong to `out`, with JSON Pointers from `path`. */
export function check(value: unknown, schemaIn: Schema, path: string, out: Issue[]): void {
  const schema = resolve(schemaIn)
  const add = (code: string, message: string): void => {
    out.push({ field: path, message, code })
  }
  if (schema.allOf) {
    const merged = mergeObjects(schema.allOf)
    // A set of objects that extend each other (`additionalProperties: false` in one of them) is one object whose
    // members are the union: this is how the contract writes "the options plus these".
    if (merged) check(value, merged, path, out)
    else for (const s of schema.allOf) check(value, s, path, out)
  }
  if (schema.oneOf || schema.anyOf) {
    const branches = (schema.oneOf ?? schema.anyOf) as Schema[]
    const results = branches.map((s) => {
      const found: Issue[] = []
      check(value, s, path, found)
      return found
    })
    const passed = results.filter((r) => r.length === 0).length
    if (passed === 0) add('invalid', 'The value matches none of the allowed shapes.')
    else if (passed > 1 && schema.oneOf)
      add('invalid', 'The value matches more than one of the exclusive shapes.')
  }
  if (schema.not) {
    const found: Issue[] = []
    check(value, schema.not, path, found)
    if (found.length === 0) add('invalid', 'The value is not allowed.')
  }
  if (schema.const !== undefined && !same(value, schema.const))
    add('unknown_value', `The value must be ${JSON.stringify(schema.const)}.`)
  if (schema.enum && !schema.enum.some((e) => same(e, value)))
    add(
      'unknown_value',
      `The value is not one of: ${schema.enum.map((e) => String(e)).join(', ')}.`,
    )

  const types =
    schema.type === undefined ? null : Array.isArray(schema.type) ? schema.type : [schema.type]
  if (types) {
    const allowed = schema.nullable && !types.includes('null') ? [...types, 'null'] : types
    if (!allowed.some((t) => matchesType(value, t))) {
      add('type', `Expected ${allowed.join(' or ')}, got ${typeOf(value)}.`)
      return
    }
  }
  if (value === null) return
  if (typeof value === 'string') {
    if (schema.minLength !== undefined && [...value].length < schema.minLength)
      add('too_short', `The text is shorter than ${schema.minLength} characters.`)
    if (schema.maxLength !== undefined && [...value].length > schema.maxLength)
      add('too_long', `The text is longer than ${schema.maxLength} characters.`)
    const re = schema.pattern ? regex(schema.pattern) : null
    if (re && !re.test(value)) add('pattern', `The text does not match ${schema.pattern}.`)
  }
  if (typeof value === 'number') {
    if (schema.minimum !== undefined && value < schema.minimum)
      add('out_of_range', `The value is below ${schema.minimum}.`)
    if (schema.maximum !== undefined && value > schema.maximum)
      add('out_of_range', `The value is above ${schema.maximum}.`)
    if (schema.exclusiveMinimum !== undefined && value <= schema.exclusiveMinimum)
      add('out_of_range', `The value must be above ${schema.exclusiveMinimum}.`)
    if (schema.exclusiveMaximum !== undefined && value >= schema.exclusiveMaximum)
      add('out_of_range', `The value must be below ${schema.exclusiveMaximum}.`)
  }
  if (Array.isArray(value)) {
    if (schema.minItems !== undefined && value.length < schema.minItems)
      add('too_short', `At least ${schema.minItems} items are needed.`)
    if (schema.maxItems !== undefined && value.length > schema.maxItems)
      add('too_long', `At most ${schema.maxItems} items are allowed.`)
    if (schema.uniqueItems && new Set(value.map((v) => JSON.stringify(v))).size !== value.length)
      add('duplicate', 'The items must be different from each other.')
    const items = schema.items
    if (items) value.forEach((v, i) => check(v, items, `${path}/${i}`, out))
  }
  if (typeof value === 'object' && !Array.isArray(value)) {
    const obj = value as Record<string, unknown>
    const keys = Object.keys(obj)
    if (schema.minProperties !== undefined && keys.length < schema.minProperties)
      add('too_short', `At least ${schema.minProperties} members are needed.`)
    if (schema.maxProperties !== undefined && keys.length > schema.maxProperties)
      add('too_long', `At most ${schema.maxProperties} members are allowed.`)
    for (const name of schema.required ?? [])
      if (!(name in obj))
        out.push({
          field: `${path}/${esc(name)}`,
          message: 'The member is required.',
          code: 'required',
        })
    const props = schema.properties ?? {}
    for (const [k, v] of Object.entries(obj)) {
      const sub = props[k]
      if (sub) check(v, sub, `${path}/${esc(k)}`, out)
      else if (schema.additionalProperties === false)
        out.push({
          field: `${path}/${esc(k)}`,
          message: 'The request has no such member.',
          code: 'unknown_field',
        })
      else if (typeof schema.additionalProperties === 'object')
        check(v, schema.additionalProperties, `${path}/${esc(k)}`, out)
    }
  }
}

/** Reads a query value as the type the contract names; a text that is not that type stays text. */
function coerce(raw: string, schema: Schema): unknown {
  const s = resolve(schema)
  const types = Array.isArray(s.type) ? s.type : s.type ? [s.type] : []
  if (types.includes('string')) return raw
  if (types.includes('boolean') && (raw === 'true' || raw === 'false')) return raw === 'true'
  if (
    (types.includes('integer') || types.includes('number')) &&
    raw.trim() !== '' &&
    !isNaN(Number(raw))
  )
    return Number(raw)
  return raw
}

/** What is wrong with the body and the query of a request to `operationId` (empty: it conforms). */
export function validateRequest(
  operationId: string,
  body: unknown,
  hasBody: boolean,
  url: URL,
): Issue[] {
  const spec = ops[operationId]
  if (!spec) return []
  const out: Issue[] = []
  if (spec.body) {
    if (hasBody) check(body, spec.body, '', out)
    else if (spec.bodyRequired)
      out.push({ field: '', message: 'The request needs a JSON body.', code: 'required' })
  }
  for (const q of spec.query ?? []) {
    const all = url.searchParams.getAll(q.name)
    if (all.length === 0) {
      if (q.required)
        out.push({ field: q.name, message: 'The query parameter is required.', code: 'required' })
      continue
    }
    const s = resolve(q.schema)
    const value =
      s.type === 'array' || (Array.isArray(s.type) && s.type.includes('array'))
        ? all.flatMap((v) => v.split(',')).map((v) => coerce(v, s.items ?? {}))
        : coerce(all[0] as string, q.schema)
    const found: Issue[] = []
    check(value, q.schema, '', found)
    for (const i of found) out.push({ ...i, field: q.name })
  }
  return out
}
