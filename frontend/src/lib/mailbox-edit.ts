type MailboxValues = Record<string, unknown>;

const editableFields = [
  "email", "rebind_email", "rebind_mailbox_api", "access_key", "password", "client_id",
  "refresh_token", "access_token", "group_id", "status", "plan_type", "trial_eligibility", "enabled",
] as const;

export function mailboxEditValues(mailbox: MailboxValues): MailboxValues {
  return { ...mailbox, plan_type: mailbox.account_type || mailbox.plan_type || "free" };
}

// The modal may stay open while a task updates the same identity. Never echo
// untouched values or fields that are computed by the server.
export function mailboxEditPatch(
  mailbox: MailboxValues, draft: MailboxValues, clearPassword = false, clearTotp = false,
): MailboxValues {
  const original = mailboxEditValues(mailbox);
  const changes: MailboxValues = {};
  for (const field of editableFields) {
    if (draft[field] !== undefined && draft[field] !== original[field]) changes[field] = draft[field];
  }
  for (const [field, clear] of [["chatgpt_password", clearPassword], ["totp_secret", clearTotp]] as const) {
    if (clear) changes[`clear_${field}`] = true;
    else if (draft[field] && draft[field] !== original[field]) changes[field] = draft[field];
  }
  return changes;
}
