import test from 'node:test'
import assert from 'node:assert/strict'
import { mailboxEditPatch, mailboxEditValues } from '../src/lib/mailbox-edit.ts'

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
