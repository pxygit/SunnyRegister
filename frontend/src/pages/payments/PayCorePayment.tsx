import { useState, type FormEvent } from 'react'
import { CheckCircle2, CircleAlert, FileText, Loader2, Plus, Radio, RefreshCw, Settings2, Wallet } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useI18n } from '@/lib/i18n-context'
import { payCorePlanLabel, type PayCoreConfig } from '@/lib/paycore'
import { payCoreError, payCorePost, usePayCore, type PayCoreNotify } from '@/lib/use-paycore'
import PayCoreOrders from './PayCoreOrders'
import PayCoreForm from './PayCoreForm'
import './paycore.css'

type View = 'new' | 'orders' | 'settings'
type Balance = { currency: string; balance: number }
const viewKey = 'sunnyregister.paycore-view'

function previousView(): View | undefined {
  try {
    const value = sessionStorage.getItem(viewKey)
    if (value === 'new' || value === 'settings' || value === 'orders') return value
  } catch { /* Private browsing may disable storage. */ }
}

export default function PayCorePayment({ refresh, notify }: { refresh: number; notify: PayCoreNotify }) {
  const zh = useI18n().language === 'zh-CN'
  const [view, setView] = useState(previousView)
  function navigate(next: View) {
    setView(next)
    try { sessionStorage.setItem(viewKey, next) } catch { /* Storage is optional. */ }
  }
  const [saved, setSaved] = useState(0)
  const [checks, setChecks] = useState(0)
  const revision = refresh + saved + checks
  const settings = usePayCore<PayCoreConfig>('settings', refresh + saved)
  const config = settings.data
  const configured = config?.configured
  const ready = configured && !settings.loading
  const ping = usePayCore<{ version: string }>(ready ? 'ping' : '', revision)
  const authorized = ready && ping.data && !ping.loading
  const plans = usePayCore<{ domains: string[] }>(authorized ? 'plans' : '', revision)
  const balance = usePayCore<{ balances: Balance[]; code?: string }>(authorized ? 'balance' : '', revision)
  const tab = view === 'orders' ? 'orders' : configured ? view ?? 'new' : 'settings'
  const cardUnavailable = balance.data?.code === 'CARD_PLATFORM_NOT_CONFIGURED' || balance.error?.includes('CARD_PLATFORM_NOT_CONFIGURED')
  const cardMessage = cardUnavailable ? payCoreError('CARD_PLATFORM_NOT_CONFIGURED · PayCore 尚未接入卡台', zh) : undefined
  const channelError = ping.error || plans.error
  const testing = settings.loading || ping.loading || plans.loading || balance.loading
  const tabs = [
    { id: 'new', label: zh ? '提交订单' : 'New order', icon: Plus },
    { id: 'orders', label: zh ? '订单记录' : 'Orders', icon: FileText },
    { id: 'settings', label: zh ? '通道配置' : 'Channel', icon: Settings2 },
  ] as const
  const status = !configured ? (zh ? '未配置' : 'Not configured') : ping.loading || settings.loading ? (zh ? '连接中' : 'Connecting')
    : ping.data ? `PayCore v${ping.data.version} · ${zh ? '已连接' : 'Connected'}` : (zh ? '连接失败' : 'Offline')
  const check = () => setChecks(n => n + 1)
  const regionNames = new Intl.DisplayNames([zh ? 'zh-CN' : 'en-US'], { type: 'region' })
  const region = (code: string) => `${regionNames.of(code.toUpperCase())} (${code.toUpperCase()})`
  return <section className="gopay-view paycore-view">
    <div className="gopay-section-title">
      <div><h2>{zh ? '协议支付' : 'Protocol payments'}</h2><p>{zh ? '通过 PayCore 管理个人订阅、团队席位、套餐升级与 Codex 额度。' : 'Manage subscriptions, team seats, upgrades and Codex credits through PayCore.'}</p></div>
      <span className={`gopay-status is-${ping.loading ? 'queued' : ping.data ? 'success' : configured ? 'failed' : 'idle'}`}><Radio size={14} />{status}</span>
    </div>
    <nav className="pc-tabs" aria-label={zh ? '协议支付功能' : 'PayCore views'}>
      {tabs.map(({ id, label, icon: Icon }) => <button type="button" key={id} aria-pressed={tab === id} disabled={id === 'new' && !configured} onClick={() => navigate(id)}><Icon size={15} />{label}</button>)}
    </nav>
    {settings.error && <div className="gopay-warning" role="alert"><CircleAlert />{settings.error}</div>}
    {!config && settings.loading && <div className="gopay-loading"><Loader2 className="animate-spin" />{zh ? '加载通道配置…' : 'Loading channel…'}</div>}
    {tab === 'orders' && <PayCoreOrders config={config} refresh={revision} notify={notify} />}
    {tab === 'settings' && config && <div className="pc-grid">
      <PayCoreSettings key={`${config.base_url}-${config.default_plan}-${config.default_country}-${config.auto_start}-${config.configured}`} config={config} region={region} notify={notify} onSaved={() => { navigate('settings'); setSaved(n => n + 1) }} />
      <section className="gopay-panel pc-health"><header><h3>{zh ? '连接检测' : 'Connection test'}</h3>
        <Button type="button" size="sm" variant="outline" onClick={check} disabled={!configured || testing}><RefreshCw size={14} className={testing ? 'animate-spin' : ''} />{zh ? '测试连接' : 'Test connection'}</Button>
      </header>
        {!configured ? <div className="gopay-empty"><Wallet /><strong>{zh ? '尚未连接 PayCore' : 'Connect your PayCore server'}</strong><span>{zh ? '保存地址和 API Key 后，系统会分别检查服务、套餐和卡台余额。' : 'Save your endpoint and API key to check service availability, products and balances.'}</span></div>
          : ping.error && !ping.loading ? <div className="gopay-warning" role="alert"><CircleAlert />{ping.error}</div>
          : <dl className="pc-details" aria-live="polite">
            <dt>PayCore</dt><dd>{ping.error || status}</dd>
            <dt>{zh ? '支付业务' : 'Products'}</dt><dd>{plans.error || (!authorized || plans.loading ? '…' : plans.data?.domains.length ?? 0)}</dd>
            <dt>{zh ? '卡台余额' : 'Card balance'}</dt><dd>{!authorized || balance.loading ? '…' : cardMessage || balance.error || balance.data?.balances?.map(row => `${row.currency} ${row.balance}`).join(' · ') || (zh ? '暂无余额数据' : 'No balance data')}</dd>
          </dl>}
        {ping.data && cardUnavailable && <p className="pc-hint">{zh ? '卡台不可用时，可在下单时指定 PayCore 卡库中已有的卡 ID。' : 'If issuing is unavailable, select a saved PayCore card by ID when ordering.'}</p>}
        {configured && ping.data && plans.data && !testing && <Button type="button" variant="outline" size="sm" onClick={() => navigate('new')}><Plus size={14} />{zh ? '新建订单' : 'New order'}</Button>}
      </section>
    </div>}
    {tab === 'new' && config && <>
      {channelError && <div className="gopay-warning" role="alert"><CircleAlert />{channelError}<Button variant="outline" size="sm" onClick={check}>{zh ? '重试' : 'Retry'}</Button></div>}
      <PayCoreForm key={`${config.base_url}-${saved}`} config={config} domains={plans.data?.domains ?? []} region={region} refresh={revision}
        connected={Boolean(authorized && plans.data && !plans.loading)} balanceError={cardMessage} notify={notify} onSubmitted={() => navigate('orders')} />
    </>}
  </section>
}

function PayCoreSettings({ config, region, notify, onSaved }: {
  config: PayCoreConfig; region: (code: string) => string; notify: PayCoreNotify; onSaved: () => void
}) {
  const zh = useI18n().language === 'zh-CN'
  const [base, setBase] = useState(config.base_url)
  const [key, setKey] = useState('')
  const [clear, setClear] = useState(false)
  const [plan, setPlan] = useState(config.default_plan)
  const [country, setCountry] = useState(config.default_country)
  const [auto, setAuto] = useState(config.auto_start)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function save(event: FormEvent) {
    event.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await payCorePost('settings', { base_url: base.trim(), api_key: key.trim(), clear_key: clear, default_plan: plan, default_country: country, auto_start: auto })
      setKey('')
      onSaved()
      notify(zh ? '已保存 PayCore 通道配置' : 'PayCore settings saved')
    } catch (cause) { setError(payCoreError(cause, zh)) }
    finally { setBusy(false) }
  }
  return <section className="gopay-panel"><header><h3>{zh ? '通道配置' : 'Channel settings'}</h3></header>
    <form className="gopay-form" onSubmit={save} autoComplete="off">
      <label>PayCore Base URL<input type="url" required value={base} readOnly={config.url_managed} onChange={event => setBase(event.target.value)} /></label>
      <p className="pc-hint">{config.url_managed ? (zh ? '服务地址由后端管理。' : 'Endpoint managed by your server.') : (zh ? '本机地址以 /v1 结尾。使用远程服务或本地账户时，请在后端设置 PAYCORE_BASE_URL。' : 'Use a local /v1 address. Set PAYCORE_BASE_URL on the backend to use a remote service or local accounts.')}</p>
      <label>PayCore API Key<input type="password" autoComplete="new-password" spellCheck={false} disabled={config.key_managed || clear} value={key} placeholder={config.key_managed ? (zh ? '服务端已配置' : 'Managed by server') : config.configured ? (zh ? '已配置，留空保持原密钥' : 'Configured, leave blank to keep') : 'api_v1_keys'} onChange={event => setKey(event.target.value)} /></label>
      {config.configured && !config.key_managed && <label className="gopay-check"><input type="checkbox" checked={clear} onChange={event => { setClear(event.target.checked); setKey('') }} />{zh ? '保存时清除已有密钥' : 'Clear the saved key when saving'}</label>}
      <div className="pc-fields">
        <label>{zh ? '默认套餐' : 'Default plan'}<select value={plan} onChange={event => {
          const next = event.target.value
          setPlan(next)
          if (!config.plan_countries[next].includes(country)) setCountry(config.plan_countries[next][0])
        }}>{config.plans.map(p => <option key={p} value={p}>{payCorePlanLabel[p]}</option>)}</select></label>
        <label>{zh ? '默认账单国家' : 'Default country'}<select value={country} onChange={event => setCountry(event.target.value)}>{config.plan_countries[plan].map(c => <option key={c} value={c}>{region(c)}</option>)}</select></label>
      </div>
      <label className="gopay-check"><input type="checkbox" checked={auto} onChange={event => setAuto(event.target.checked)} />{zh ? '确认订单后默认自动执行' : 'Start confirmed orders automatically by default'}</label>
      {error && <div className="gopay-warning" role="alert"><CircleAlert />{error}</div>}
      <div className="pc-actions"><Button disabled={busy} type="submit">{busy ? <Loader2 className="animate-spin" size={16} /> : <CheckCircle2 size={16} />}{zh ? '保存配置' : 'Save settings'}</Button></div>
    </form>
  </section>
}
