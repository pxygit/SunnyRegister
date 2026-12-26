import test from 'node:test'
import assert from 'node:assert/strict'
import { domainLabel, manualSession, payCoreProduct, payCoreRegions, priceLabel, productError, productLabel, statusLabel } from '../src/lib/paycore.ts'

const form = { domain: 'subscribe', country: 'jp', plan: 'pro5', standard: 4, premium: 1, quantity: 500 }

test('reusing a form across domains never submits unrelated seat, credit or plan data', () => {
  const clean = { ...form, plan: '', standard: 0, premium: 0, quantity: 0 }
  assert.deepEqual(payCoreProduct(form), { ...clean, plan: 'pro5' })
  assert.deepEqual(payCoreProduct({ ...form, domain: 'business' }), { ...clean, domain: 'business', standard: 4, premium: 1 })
  assert.deepEqual(payCoreProduct({ ...form, domain: 'codex_credit', country: 'ph' }), { ...clean, domain: 'codex_credit', country: 'ph', quantity: 500 })
  for (const domain of ['upgrade_pro5', 'upgrade_pro20', 'upgrade_promax']) {
    assert.deepEqual(payCoreProduct({ ...form, domain }), { ...clean, domain })
    assert.match(domainLabel(domain, true), /^升级至 Pro/)
  }
  assert.equal(productLabel(form, false), 'ChatGPT Pro 5×')
})

test('Business requires 2–200 total seats, including at least one standard seat', () => {
  const validate = (standard, premium) => productError({ ...form, domain: 'business', standard, premium }, true)
  for (const seats of [[1, 1], [2, 0], [1, 199], [200, 0]]) assert.equal(validate(...seats), '')
  for (const seats of [[0, 2], [2, -1], [1, 0], [1, 200], [200, 1], [1.5, 1], [1, 1.5]]) assert.ok(validate(...seats))
})

test('Codex credit quantity follows the reference minimum, maximum and increments', () => {
  const validate = quantity => productError({ ...form, domain: 'codex_credit', quantity }, false)
  for (const quantity of [250, 500, 250000]) assert.equal(validate(quantity), '')
  for (const quantity of [NaN, 0, 249, 251, 250.5, 250250]) assert.ok(validate(quantity))
})

test('prices preserve minor units and never label an unresolved quote as free', () => {
  const price = (currency, pending = false, amount_minor = 12345) => priceLabel({ currency, pending, amount_minor }, true)
  for (const currency of ['JPY', 'KRW', 'CLP', 'VND', 'IDR']) assert.equal(price(currency), `${currency} 12,345`)
  for (const currency of ['PHP', 'GBP', 'CAD', 'USD']) assert.equal(price(currency), `${currency} 123.45`)
  assert.equal(price('JPY', true, 0), 'JPY · 金额待定')
  assert.equal(price('USD', false, 0), 'USD 0.00')
  assert.equal(statusLabel('unknown', false), 'Unconfirmed')
  assert.equal(statusLabel('closed', true), '未建单')
})

test('manual sessions send only a single selected identity and access token', () => {
  const raw = JSON.stringify({ user: { email: 'buyer@example.test', id: 'test-id', password: 'unused' }, account: { id: 'unit', plan: 'unused' }, auth: { access_token: ' test-token ' }, sessionToken: 'unused', refresh_token: 'unused' })
  const parsed = manualSession(raw)
  assert.deepEqual(manualSession(JSON.stringify(raw)), parsed)
  assert.equal(parsed.email, 'buyer@example.test')
  assert.deepEqual(JSON.parse(parsed.session_json), { user: { email: parsed.email, id: 'test-id' }, account: { id: 'unit' }, accessToken: 'test-token' })
  for (const invalid of ['{}', 'null', '[{}]', 'malformed', '{"user":{"email":"a@b"}}', '{"accessToken":"token"}', '{"user":{"email":"@"},"accessToken":"token"}']) {
    assert.equal(manualSession(invalid), null)
  }
  const malformed = manualSession(JSON.stringify({ user: { email: parsed.email, id: { token: 'unused' } }, accessToken: 'test-token' }))
  assert.doesNotMatch(malformed.session_json, /unused/)
})

test('country choices follow the specific plan for subscriptions and domain for other products', () => {
  const config = { countries: { subscribe: ['ph', 'eg', 'jp'], business: ['cl', 'jp'] }, plan_countries: { plus: ['ph', 'jp'], go: ['ph', 'eg', 'jp'], pro5: ['jp'] } }
  assert.deepEqual(payCoreRegions(config, 'subscribe', 'plus'), ['ph', 'jp'])
  assert.deepEqual(payCoreRegions(config, 'subscribe', 'go'), ['ph', 'eg', 'jp'])
  assert.deepEqual(payCoreRegions(config, 'subscribe', 'pro5'), ['jp'])
  assert.deepEqual(payCoreRegions(config, 'business', 'pro5'), ['cl', 'jp'])
})
