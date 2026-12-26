export type PayCoreProduct = {
  domain: string
  country: string
  plan: string
  standard: number
  premium: number
  quantity: number
}

export type PayCorePrice = { amount_minor: number; currency: string; pending: boolean }
export type PayCoreQuote = { request_id: string; price: PayCorePrice; base_url: string }
export type PayCoreOrder = PayCoreQuote & {
  id: number
  product: PayCoreProduct
  task_id: string
  account: string
  pool_id?: number
  status: string
  error_code: string
  last_error: string
  card_masked: string
  exit_ip: string
  auto_start: boolean
  created_at: string
  updated_at: string
}
export type PayCoreConfig = {
  base_url: string
  configured: boolean
  key_managed: boolean
  url_managed: boolean
  session_enabled: boolean
  default_plan: string
  default_country: string
  auto_start: boolean
  countries: Record<string, string[]>
  plan_countries: Record<string, string[]>
  plans: string[]
}

export function payCoreRegions(config: Pick<PayCoreConfig, 'countries' | 'plan_countries'>, domain: string, plan: string) {
  return domain === 'subscribe' ? config.plan_countries[plan] : config.countries[domain]
}

export function payCoreProduct(form: PayCoreProduct): PayCoreProduct {
  const { domain, country } = form
  return {
    domain, country,
    plan: domain === 'subscribe' ? form.plan : '',
    standard: domain === 'business' ? form.standard : 0,
    premium: domain === 'business' ? form.premium : 0,
    quantity: domain === 'codex_credit' ? form.quantity : 0,
  }
}

export function productError(product: PayCoreProduct, zh: boolean) {
  if (product.domain === 'business') {
    const { standard, premium } = product
    if (!Number.isInteger(standard) || !Number.isInteger(premium) || standard < 1 || premium < 0 || standard + premium < 2 || standard + premium > 200) {
      return zh ? '共需 2–200 个席位，至少包含一个标准席位。' : 'Choose 2–200 seats with at least one standard seat.'
    }
  }
  if (product.domain === 'codex_credit' && (product.quantity < 250 || product.quantity > 250000 || product.quantity % 250 !== 0)) {
    return zh ? '额度为 250–250000，按 250 递增。' : 'Choose 250–250,000 credits in steps of 250.'
  }
  return ''
}

export const payCorePlanLabel: Record<string, string> = { plus: 'Plus', go: 'Go', pro5: 'Pro 5×', pro20: 'Pro 20×', promax: 'Pro Max' }
export function domainLabel(key: string, zh: boolean) {
  const names: Record<string, string> = {
    subscribe: zh ? '个人订阅' : 'Subscription', business: zh ? 'Business 团队版' : 'Business',
    codex_credit: zh ? 'Codex 额度' : 'Codex credits',
  }
  if (key.startsWith('upgrade_')) return `${zh ? '升级至' : 'Upgrade to'} ${payCorePlanLabel[key.slice(8)] ?? key}`
  return names[key] ?? key
}

export function productLabel(p: PayCoreProduct, zh: boolean) {
  if (p.domain === 'subscribe') return `ChatGPT ${payCorePlanLabel[p.plan] || p.plan}`
  if (p.domain === 'business') return zh ? `Business · 标准 ${p.standard} / 高级 ${p.premium}` : `Business · ${p.standard} standard / ${p.premium} premium`
  if (p.domain === 'codex_credit') return `Codex · ${p.quantity} credits`
  return domainLabel(p.domain, zh)
}

export function priceLabel(price: PayCorePrice, zh: boolean) {
  if (price.pending) return `${price.currency} · ${zh ? '金额待定' : 'Pending'}`
  const fractionDigits = ['JPY', 'KRW', 'CLP', 'VND', 'IDR'].includes(price.currency) ? 0 : 2
  const amount = (price.amount_minor / 10 ** fractionDigits).toLocaleString(zh ? 'zh-CN' : 'en-US', {
    minimumFractionDigits: fractionDigits, maximumFractionDigits: fractionDigits,
  })
  return `${price.currency} ${amount}`
}

export function statusLabel(status: string, zh: boolean) {
  const names: Record<string, [string, string]> = {
    submitting: ['提交中', 'Submitting'], queued: ['排队中', 'Queued'], running: ['执行中', 'Running'],
    manual_review: ['人工复核', 'Review required'], completed: ['已完成', 'Completed'], failed: ['失败', 'Failed'],
    cancelled: ['已取消', 'Cancelled'], closed: ['未建单', 'Not placed'], unknown: ['待核对', 'Unconfirmed'],
  }
  return names[status]?.[zh ? 0 : 1] ?? status
}

export function manualSession(raw: string) {
  try {
    const first = JSON.parse(raw)
    const data = typeof first === 'string' ? JSON.parse(first) : first
    const email = data.user?.email
    const token = data.accessToken ?? data.access_token ?? data.auth?.accessToken ?? data.auth?.access_token
    if (typeof email !== 'string' || !/^[^\s@]+@[^\s@]+$/.test(email) || typeof token !== 'string' || !token.trim()) return null
    const userID = typeof data.user.id === 'string' ? data.user.id : undefined
    const accountID = typeof data.account?.id === 'string' ? data.account.id : undefined
    return { email, session_json: JSON.stringify({ user: { email, id: userID }, account: { id: accountID }, accessToken: token.trim() }) }
  } catch { return null }
}
