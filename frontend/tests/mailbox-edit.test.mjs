import test from 'node:test'
import assert from 'node:assert/strict'
import { mailboxBatchPatch, mailboxEditPatch, mailboxEditValues, mailboxFiltersAfterBatch, mailboxFiltersAfterSave } from '../src/lib/mailbox-edit.ts'

const original = {
  id: 1, group_id: 2, enabled: true, email: 'primary@example.org', status: '已注册',
  account_type: 'free', plan_type: 'plus', trial_eligibility: 'unknown', access_token: 'old',
  access_key: 'opaque', rebind_email: '', rebind_mailbox_api: '',
  chatgpt_password: 'unchanged', totp_secret: 'unchanged', raw: 'snapshot',
}

test('an unrelated edit cannot overwrite later changes on the same row', () => {
  const draft = { ...mailboxEditValues(original), group_id: 7, id: 9, raw: 'stale' }
  const patch = mailboxEditPatch(original, draft)
  assert.deepEqual(patch, { group_id: 7 })
  const current = { ...original, access_token: 'new', status: 'updated', trial_eligibility: 'eligible' }
  assert.deepEqual({ ...current, ...patch }, { ...current, group_id: 7 })
  assert.deepEqual(mailboxEditPatch(original, mailboxEditValues(original)), {})
})

test('explicit clears, false and custom text survive serialization', () => {
  const edits = { access_key: '', rebind_mailbox_api: '  custom::data  ', access_token: '', enabled: false }
  const draft = { ...mailboxEditValues(original), ...edits }
  assert.deepEqual(mailboxEditPatch(original, draft), edits)
  assert.deepEqual(mailboxEditPatch(original, { access_key: '  custom pickup  ' }), { access_key: '  custom pickup  ' })
})

test('login fields require explicit clearing and ignore unedited values', () => {
  const draft = { ...mailboxEditValues(original), chatgpt_password: '', totp_secret: '' }
  assert.deepEqual(mailboxEditPatch(original, draft), {})
  assert.deepEqual(mailboxEditPatch(original, draft, true, true), { clear_chatgpt_password: true, clear_totp_secret: true })
})

test('saving a replacement keeps matching filters and releases only conflicts', () => {
  const filters = { query: 'PRIMARY', group: 2, status: '已注册', plan: 'plus', enabled: '', rebind: 'missing', password: 'present', totp: 'missing' }
  const saved = { ...original, rebind_email: 'new@example.org', has_chatgpt_password: true, has_totp_secret: false }
  assert.deepEqual(mailboxFiltersAfterSave(filters, saved), { ...filters, rebind: '' })
  const matching = { ...filters, query: 'NEW@', rebind: 'present' }
  assert.deepEqual(mailboxFiltersAfterSave(matching, saved), matching)
  assert.deepEqual(mailboxFiltersAfterSave(matching, { ...saved, group_id: 5, rebind_email: '', status: '已接码', plan_type: 'pro', has_chatgpt_password: false, has_totp_secret: true }),
    { query: '', group: 0, status: '', plan: '', enabled: '', rebind: '', password: '', totp: '' })
})

test('batch edits do not reset untouched fields, and can explicitly disable or choose free', () => {
  assert.deepEqual(mailboxBatchPatch({}), {})
  assert.deepEqual(mailboxBatchPatch({ group_id: '7', enabled: '', status: '', plan_type: '' }), { group_id: 7 })
  assert.deepEqual(mailboxBatchPatch({ enabled: 'false', plan_type: 'free', email: 'unrelated' }), { enabled: false, plan_type: 'free' })
  assert.deepEqual(mailboxBatchPatch({ enabled: 'true', status: '已接码' }), { enabled: true, status: '已接码' })
})

test('a batch edit releases only the filters contradicted by edited fields', () => {
  const filters = { query: 'primary', group: 2, status: '已注册', plan: 'team', enabled: '', rebind: 'present', password: '', totp: 'missing' }
  assert.deepEqual(mailboxFiltersAfterBatch(filters, { enabled: false }), filters)
  assert.deepEqual(mailboxFiltersAfterBatch(filters, { group_id: 4 }), { ...filters, group: 0 })
  assert.deepEqual(mailboxFiltersAfterBatch(filters, { plan_type: 'free', status: '已接码' }), { ...filters, plan: '', status: '' })
})

test('the editor shows the list plan and falls back for unregistered mailboxes', () => {
  assert.equal(mailboxEditValues({ account_type: 'unknown', plan_type: 'team' }).plan_type, 'team')
  assert.equal(mailboxEditValues({ account_type: 'free', plan_type: '-' }).plan_type, 'free')
  assert.equal(mailboxEditValues({ plan_type: 'free' }).plan_type, 'free')
})

test('enabled filters survive matching saves and release only conflicting edits', () => {
  const filters = { query: 'primary', group: 2, status: '已注册', plan: 'plus', enabled: 'true', rebind: '', password: '', totp: '' }
  const saved = { ...original, has_chatgpt_password: false, has_totp_secret: false }
  assert.deepEqual(mailboxFiltersAfterSave(filters, saved), filters)
  assert.deepEqual(mailboxFiltersAfterSave(filters, { ...saved, enabled: false }), { ...filters, enabled: '' })
  assert.deepEqual(mailboxFiltersAfterBatch(filters, { enabled: true }), filters)
  assert.deepEqual(mailboxFiltersAfterBatch(filters, { enabled: false }), { ...filters, enabled: '' })
  const disabled = { ...filters, enabled: 'false' }
  assert.deepEqual(mailboxFiltersAfterBatch(disabled, { enabled: false }), disabled)
  assert.deepEqual(mailboxFiltersAfterBatch(disabled, { enabled: true }), { ...disabled, enabled: '' })
  assert.deepEqual(mailboxFiltersAfterBatch(disabled, { status: '已注册' }), disabled)
})
