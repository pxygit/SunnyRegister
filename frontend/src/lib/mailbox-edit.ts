type MailboxValues = Record<string, unknown>;

const editableFields = [
  "email", "rebind_email", "rebind_mailbox_api", "access_key", "password", "client_id",
  "refresh_token", "access_token", "group_id", "status", "plan_type", "trial_eligibility", "enabled",
] as const;

export function mailboxEditValues(mailbox: MailboxValues): MailboxValues {
  const displayPlan = mailbox.plan_type === "-" ? "" : mailbox.plan_type;
  return { ...mailbox, plan_type: displayPlan || mailbox.account_type || "free" };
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

type Presence = "" | "present" | "missing";
export type MailboxFilters = {
  query: string;
  group: number;
  status: string;
  plan: string;
  enabled: "" | "true" | "false";
  rebind: Presence;
  password: Presence;
  totp: Presence;
};

// Only filters that no longer include the saved row need to be relaxed.
// Keep the user's sort, page size, and every other constraint intact.
export function mailboxFiltersAfterSave(filters: MailboxFilters, saved: MailboxValues): MailboxFilters {
  const next = mailboxFiltersAfterBatch(filters, saved);
  const query = filters.query.trim().toLowerCase();
  if (query && ![saved.email, saved.rebind_email].some(value => String(value ?? "").toLowerCase().includes(query))) next.query = "";
  const matches = (filter: Presence, exists: boolean) => !filter || (filter === "present") === exists;
  if (!matches(filters.rebind, !!String(saved.rebind_email ?? "").trim())) next.rebind = "";
  if (!matches(filters.password, !!saved.has_chatgpt_password)) next.password = "";
  if (!matches(filters.totp, !!saved.has_totp_secret)) next.totp = "";
  return next;
}

export function mailboxBatchPatch(draft: Record<string, string>): MailboxValues {
  const changes: MailboxValues = {};
  if (Number(draft.group_id) > 0) changes.group_id = Number(draft.group_id);
  if (draft.status) changes.status = draft.status;
  if (draft.plan_type) changes.plan_type = draft.plan_type;
  if (draft.enabled === "true" || draft.enabled === "false") changes.enabled = draft.enabled === "true";
  return changes;
}

export function mailboxFiltersAfterBatch(filters: MailboxFilters, changes: MailboxValues): MailboxFilters {
  const next = { ...filters };
  if (filters.group && "group_id" in changes && filters.group !== Number(changes.group_id)) next.group = 0;
  if (filters.status && "status" in changes && filters.status !== changes.status) next.status = "";
  if (filters.plan && "plan_type" in changes && filters.plan !== changes.plan_type) next.plan = "";
  if (filters.enabled && "enabled" in changes && filters.enabled !== String(changes.enabled)) next.enabled = "";
  return next;
}
