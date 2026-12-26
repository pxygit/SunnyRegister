import { useState } from 'react'
import { ArrowRight, Calculator, CircleAlert, Loader2, ReceiptText, RefreshCw } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ListSearchInput } from '@/components/ui/list-search-input'
import { useI18n } from '@/lib/i18n-context'
import { apiErrorStatus } from '@/lib/utils'
import {
  domainLabel, manualSession, payCorePlanLabel, payCoreProduct, payCoreRegions, priceLabel, productError, productLabel, statusLabel,
  type PayCoreConfig, type PayCoreOrder, type PayCoreProduct, type PayCoreQuote,
} from '@/lib/paycore'
import { payCoreError, payCorePost, usePayCore, type PayCoreNotify } from '@/lib/use-paycore'
import PayCoreDialog from './PayCoreDialog'

type Account = { id: number; email: string; plan_type?: string }
type ProxyItem = { id: number; country: string; status: string; exit_ip: string; latency_ms: number }
type Source = 'pool' | 'local' | 'manual'

type Props = {
  config: PayCoreConfig
  domains: string[]
  connected: boolean
  balanceError?: string
  region: (code: string) => string
  refresh: number
  notify: PayCoreNotify
  onSubmitted: () => void
}

export default function PayCoreForm({ config, domains, connected, balanceError, region, refresh, notify, onSubmitted }: Props) {
  const zh = useI18n().language === 'zh-CN'
  const [form, setForm] = useState<PayCoreProduct>({ domain: 'subscribe', country: config.default_country, plan: config.default_plan, standard: 2, premium: 0, quantity: 250 })
  const [source, setSource] = useState<Source>('pool')
  const [accountID, setAccountID] = useState('')
  const [search, setSearch] = useState('')
  const [filter, setFilter] = useState('')
  const [proxyID, setProxyID] = useState('')
  const [cardID, setCardID] = useState('')
  const [billName, setBillName] = useState('')
  const [session, setSession] = useState('')
  const [auto, setAuto] = useState(config.auto_start)
  const [retry, setRetry] = useState(0)
  const [busy, setBusy] = useState<'quote' | 'submit' | ''>('')
  const [quote, setQuote] = useState<PayCoreQuote>()
  const [error, setError] = useState('')
  const [confirm, setConfirm] = useState(false)
  const accountsPath = source === 'pool' ? `accounts?status=${filter}` : source === 'local' ? `local-accounts?search=${encodeURIComponent(search)}` : ''
  const accounts = usePayCore<{ accounts: Account[] }>(connected ? accountsPath : '', refresh + retry)
  const proxies = usePayCore<{ proxies: ProxyItem[] }>(connected ? `proxies?country=${form.country}` : '', refresh + retry)
  const available = (accounts.data?.accounts ?? []).filter(row => source === 'local' || `${row.id} ${row.email}`.toLowerCase().includes(search.toLowerCase()))
  const account = available.find(row => String(row.id) === accountID)
  const choices = (proxies.data?.proxies ?? []).filter(p => (!p.status || p.status === 'healthy') && p.country.toLowerCase() === form.country)
  const proxy = choices.find(p => String(p.id) === proxyID)
  const manual = source === 'manual' ? manualSession(session) : null
  const email = manual?.email || account?.email || ''
  const product = payCoreProduct(form)
  const invalid = productError(product, zh)
  const validCard = !cardID || (/^[1-9]\d*$/.test(cardID) && Number.isSafeInteger(Number(cardID)))
  const canQuote = connected && domains.includes(form.domain) && !invalid && !busy
  const canSubmit = canQuote && quote && quote.base_url === config.base_url && email && validCard && (!proxyID || (proxy && !proxies.loading)) && !accounts.loading
  const accountLabel = source === 'pool' && account ? `#${account.id} · ${email}` : email
  function change(patch: Partial<PayCoreProduct>) {
    const next = { ...form, ...patch }
    const countries = payCoreRegions(config, next.domain, next.plan)
    if (!countries.includes(next.country)) next.country = countries[0]
    if (next.country !== form.country) setProxyID('')
    setForm(next)
    setError('')
    setQuote(undefined)
  }
  function changeSource(value: Source) {
    setSource(value)
    setAccountID('')
    setSearch('')
    setSession('')
    setError('')
  }
  async function getPrice() {
    if (!canQuote) return
    setBusy('quote')
    setError('')
    setQuote(undefined)
    try {
      const result = await payCorePost<PayCoreQuote>('price', product)
      if (result.base_url !== config.base_url) throw new Error(zh ? '通道配置已更改，请刷新数据。' : 'Channel changed. Refresh the page.')
      setQuote(result)
    } catch (cause) { setError(payCoreError(cause, zh)) }
    finally { setBusy('') }
  }
  async function submit() {
    if (!canSubmit || !confirm) return
    setBusy('submit')
    setError('')
    try {
      const result = await payCorePost<PayCoreOrder>('orders', {
        ...quote, product, auto_start: auto, card_id: Number(cardID), proxy_id: proxy?.id ?? 0, bill_name: billName.trim(), confirmed: true,
        ...(source === 'pool' ? { account_id: account?.id, pool_status: filter, email } : source === 'local' ? { session_id: account?.id, email } : manual),
      })
      const problem = ['failed', 'unknown'].includes(result.status)
      notify([result.task_id || `#${result.id}`, statusLabel(result.status, zh), payCoreError(result.last_error, zh)].filter(Boolean).join(' · '), problem ? 'error' : 'ok')
      setSession('')
      onSubmitted()
    } catch (cause) {
      const status = apiErrorStatus(cause)
      if (status === null || status >= 500) {
        notify(zh ? '未收到完整的提交结果，请在订单记录中核对后再操作。' : 'No confirmation received. Check your orders before submitting again.', 'error')
        setSession('')
        onSubmitted()
      } else {
        setError(payCoreError(cause, zh))
        setQuote(undefined)
      }
    } finally { setBusy(''); setConfirm(false) }
  }
  const summary = <dl className="pc-details">
    <dt>{zh ? '业务' : 'Product'}</dt><dd>{productLabel(product, zh)}</dd>
    <dt>{zh ? '账单国家' : 'Country'}</dt><dd>{region(form.country)}</dd>
    <dt>{zh ? '支付账户' : 'Account'}</dt><dd>{accountLabel || (zh ? '未选择' : 'Not selected')}</dd>
    <dt>{zh ? '支付卡' : 'Card'}</dt><dd>{cardID ? `PayCore #${cardID}` : (zh ? '由 PayCore 分配' : 'Assigned by PayCore')}</dd>
    {proxy && <><dt>{zh ? '通道出口' : 'PayCore endpoint'}</dt><dd>#{proxy.id} · {proxy.exit_ip || proxy.country}</dd></>}
    {billName.trim() && <><dt>{zh ? '账单姓名' : 'Billing name'}</dt><dd>{billName.trim()}</dd></>}
    <dt>{zh ? '执行方式' : 'Execution'}</dt><dd>{auto ? (zh ? '确认后执行' : 'Start on confirmation') : (zh ? '仅创建订单' : 'Create only')}</dd>
  </dl>
  const pending = quote?.price.pending && <div className="gopay-warning"><CircleAlert />{zh ? '通道暂未确定金额，实际费用由建单时的结账结果决定。' : 'The amount is pending. Checkout will determine the final price.'}</div>
  return <div className="pc-grid">
    <section className="gopay-panel"><header><h3>{zh ? '订单信息' : 'Order details'}</h3>
      <Button size="sm" variant="outline" type="button" onClick={() => setRetry(n => n + 1)} disabled={!connected || Boolean(busy) || accounts.loading || proxies.loading}><RefreshCw size={14} className={accounts.loading || proxies.loading ? 'animate-spin' : ''} />{zh ? '刷新账户与出口' : 'Refresh resources'}</Button>
    </header>
      <fieldset className="gopay-form" disabled={Boolean(busy)}>
        <div className="pc-fields">
          <label>{zh ? '支付业务' : 'Product'}<select value={form.domain} onChange={event => change({ domain: event.target.value })}>{Object.keys(config.countries).map(key => <option key={key} value={key} disabled={connected && !domains.includes(key)}>{domainLabel(key, zh)}</option>)}</select></label>
          <label>{zh ? '账单国家' : 'Billing country'}<select value={form.country} onChange={event => change({ country: event.target.value })}>{payCoreRegions(config, form.domain, form.plan).map(code => <option value={code} key={code}>{region(code)}</option>)}</select></label>
          {form.domain === 'subscribe' && <label>{zh ? '订阅套餐' : 'Plan'}<select value={form.plan} onChange={event => change({ plan: event.target.value })}>{config.plans.map(key => <option key={key} value={key}>{payCorePlanLabel[key]}</option>)}</select></label>}
          {form.domain === 'business' && <>
            <label>{zh ? '标准席位' : 'Standard seats'}<input type="number" min={1} max={200} value={form.standard || ''} onChange={event => change({ standard: Number(event.target.value) })} /></label>
            <label>{zh ? '高级席位' : 'Premium seats'}<input type="number" min={0} max={199} value={form.premium} onChange={event => change({ premium: Number(event.target.value) })} /></label>
          </>}
          {form.domain === 'codex_credit' && <label>{zh ? '额度数量' : 'Credit quantity'}<input type="number" min={250} max={250000} step={250} value={form.quantity || ''} onChange={event => change({ quantity: Number(event.target.value) })} /></label>}
          <label>{zh ? '通道出口' : 'PayCore endpoint'}<select value={proxyID} disabled={proxies.loading} onChange={event => setProxyID(event.target.value)}>
            <option value="">{zh ? '由 PayCore 分配' : 'Assigned by PayCore'}</option>
            {choices.map(p => <option key={p.id} value={p.id}>#{p.id} · {p.exit_ip || p.country} {p.latency_ms > 0 ? `· ${p.latency_ms} ms` : ''}</option>)}
            {proxyID && !proxy && <option disabled value={proxyID}>{zh ? '出口已不可用，请重选' : 'Select another endpoint'}</option>}
          </select></label>
        </div>
        {connected && !domains.includes(form.domain) && <div role="alert" className="gopay-warning"><CircleAlert />{zh ? '当前通道未提供此项业务，请选择其他业务或检查通道。' : 'This service does not offer the selected product.'}</div>}
        {(invalid || proxies.error) && <div className="gopay-warning" role="alert"><CircleAlert />{invalid || proxies.error}</div>}
        <div className="pc-fields pc-account">
          <label>{zh ? '账户来源' : 'Account source'}<select value={source} onChange={event => changeSource(event.target.value as Source)}>
            <option value="pool">{zh ? 'PayCore 账户池' : 'PayCore accounts'}</option>
            <option disabled={!config.session_enabled} value="local">{zh ? '本地账户' : 'Local account'}</option>
            <option disabled={!config.session_enabled} value="manual">{zh ? '手填 Session' : 'Enter session'}</option>
          </select></label>
          {source === 'pool' && <label>{zh ? '当前套餐' : 'Current plan'}<select value={filter} onChange={event => { setFilter(event.target.value); setAccountID('') }}>
            <option value="">{zh ? '全部套餐' : 'All plans'}</option>{['free', 'plus', 'go', 'pro'].map(p => <option value={p} key={p}>{p}</option>)}
          </select></label>}
          {source !== 'manual' ? <>
            <label>{zh ? '搜索账户' : 'Find account'}<ListSearchInput value={search} onCommit={value => { setSearch(value); setAccountID('') }} placeholder={zh ? '按邮箱搜索' : 'Search by email'} /></label>
            <label className={source === 'local' ? 'pc-wide' : ''}>{zh ? '支付账户' : 'Account'}<select value={accountID} disabled={accounts.loading} onChange={event => setAccountID(event.target.value)}>
              <option value="">{accounts.loading ? (zh ? '加载中…' : 'Loading…') : !available.length ? (zh ? '无匹配账户' : 'No matches') : (zh ? '选择账户' : 'Select account')}</option>
              {available.map(row => <option key={row.id} value={row.id}>#{row.id} · {row.email}{row.plan_type && ` · ${row.plan_type}`}</option>)}
            </select></label>
          </> : <label className="pc-wide">Session JSON<textarea autoComplete="off" spellCheck={false} value={session} onChange={event => setSession(event.target.value)} placeholder={zh ? '包含 user.email 和 accessToken 的单个会话' : 'One session with user.email and accessToken'} /></label>}
        </div>
        {!config.session_enabled && <p className="pc-hint">{zh ? '使用本地账户或手填会话时，需先在后端指定 PAYCORE_BASE_URL。' : 'Set PAYCORE_BASE_URL on your server to enable local and manual accounts.'}</p>}
        {source === 'manual' && session && !manual && <div role="alert" className="gopay-warning"><CircleAlert />{zh ? '会话格式有误，需包含 user.email 和 accessToken。' : 'A session with user.email and accessToken is required.'}</div>}
        {accounts.error && accounts.error !== proxies.error && <div className="gopay-warning" role="alert"><CircleAlert />{accounts.error}</div>}
        <div className="pc-fields">
          <label>{zh ? '卡库 ID（可选）' : 'Saved card ID (optional)'}<input type="number" min={1} step={1} value={cardID} onChange={event => setCardID(event.target.value)} placeholder={zh ? '留空使用通道配置' : 'Use channel default'} /></label>
          <label>{zh ? '账单姓名（可选）' : 'Billing name (optional)'}<input autoComplete="off" maxLength={100} value={billName} onChange={event => setBillName(event.target.value)} placeholder={zh ? '与支付卡一致' : 'Name on card'} /></label>
        </div>
        {!validCard && <div role="alert" className="gopay-warning"><CircleAlert />{zh ? '卡库 ID 必须是正整数。' : 'Enter a positive card ID.'}</div>}
        <label className="gopay-check"><input type="checkbox" checked={auto} onChange={event => setAuto(event.target.checked)} /><span>{zh ? '确认后自动执行' : 'Start after confirmation'}<small>{zh ? '取消勾选后仅建单，需在 PayCore 控制台启动。' : 'If unchecked, start the order in the PayCore console.'}</small></span></label>
      </fieldset>
    </section>
    <section className="gopay-panel pc-summary"><header><h3><ReceiptText size={16} />{zh ? '订单预览' : 'Review order'}</h3></header>
      {summary}
      <div className="pc-quote" aria-live="polite"><span>{zh ? '预估金额' : 'Estimated total'}</span><strong>{quote ? priceLabel(quote.price, zh) : (zh ? '尚未询价' : 'Not quoted')}</strong></div>
      {pending}
      {balanceError && !cardID && <div className="gopay-warning"><CircleAlert /><span>{balanceError}<br />{zh ? '如有卡库记录，可填写卡库 ID。' : 'You may use a saved card ID.'}</span></div>}
      {error && <div role="alert" className="gopay-warning"><CircleAlert />{error}</div>}
      <div className="pc-actions"><Button type="button" variant="outline" disabled={!canQuote} onClick={getPrice}>{busy === 'quote' ? <Loader2 size={16} className="animate-spin" /> : <Calculator size={16} />}{zh ? '查询价格' : 'Get quote'}</Button>
        <Button type="button" disabled={!canSubmit} onClick={() => setConfirm(true)}>{zh ? '核对订单' : 'Review'}<ArrowRight size={16} /></Button></div>
    </section>
    {confirm && quote && <PayCoreDialog title={zh ? '确认提交订单' : 'Confirm order'} busy={Boolean(busy)} close={() => setConfirm(false)}>
      {summary}
      <div className="pc-quote"><span>{zh ? '预估金额' : 'Estimated total'}</span><strong>{priceLabel(quote.price, zh)}</strong></div>
      {pending}
      {source !== 'pool' && <p className="pc-hint">{zh ? '确认后将向以下服务发送所选账户的访问令牌和账户标识。' : 'Confirmation sends the selected access token and account identity to this server.'} {quote.base_url}</p>}
      <div className="pc-actions"><Button variant="outline" disabled={Boolean(busy)} onClick={() => setConfirm(false)}>{zh ? '返回修改' : 'Edit'}</Button>
        <Button disabled={!canSubmit} onClick={submit}>{busy && <Loader2 size={16} className="animate-spin" />}{auto ? (zh ? '确认并执行支付' : 'Confirm and pay') : (zh ? '确认创建订单' : 'Create order')}</Button></div>
    </PayCoreDialog>}
  </div>
}
