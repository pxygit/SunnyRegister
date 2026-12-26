import test from 'node:test'
import assert from 'node:assert/strict'
import { paymentMethodLabel, paymentProbeRows } from '../src/lib/payment-probe.ts'

test('a confirmed provider is rendered only for its measured country', () => {
  const rows = paymentProbeRows({
    VN: { egress_country: 'US', egress_verified: true, classification: 'egress_denied', error: 'mismatch', previous_methods: ['momo'] },
    JP: { egress_country: 'JP', egress_verified: true, classification: 'eligible', conclusive: true,
      methods: ['card', 'future_wallet_v2'], method_results: { future_wallet_v2: { raw_methods: ['future.wallet:v2'], evidence_sources: ['stripe_elements'] } } },
  })
  assert.deepEqual(rows.map(row => row.country), ['JP', 'VN'])
  assert.deepEqual(rows[0].methods, ['Card', 'future_wallet_v2'])
  assert.deepEqual(rows[0].evidence, [{label: 'future_wallet_v2', raw: 'future.wallet:v2', sources: 'stripe_elements'}])
  assert.equal(rows[1].exit, 'US')
  assert.equal(rows[1].state, 'failed')
  assert.deepEqual(rows[1].previous, ['MoMo'])
  assert.deepEqual(rows[1].methods, [])
})

test('history, empty lists and contradictory results never count as current methods', () => {
  const rows = paymentProbeRows({
    GB: { methods: ['paypal'] },
    JP: { methods: ['card'], classification: 'unknown' },
    PL: { methods: [], classification: 'eligible', conclusive: true, egress_country: 'PL', egress_verified: true },
    US: { methods: ['card'], classification: 'eligible', conclusive: true, egress_country: 'JP', egress_verified: true },
  })
  assert.deepEqual(rows.map(row => row.state), ['legacy', 'unknown', 'unknown', 'unknown'])
  assert.deepEqual(rows[0].previous, ['PayPal'])
  assert.deepEqual(rows.flatMap(row => row.methods), [])
  assert.deepEqual(paymentProbeRows(null), [])
  assert.equal(paymentMethodLabel('constructor'), 'constructor')
})
