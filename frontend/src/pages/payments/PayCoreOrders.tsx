import { useContext, useEffect, useState } from 'react'
import { ChevronLeft, ChevronRight, CircleAlert, FileText, Loader2, RefreshCw, Search } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ListSearchInput } from '@/components/ui/list-search-input'
import { ResizableDataTable, RowActions } from '@/components/ui/data-table'
import { useI18n } from '@/lib/i18n-context'
import { PageActivityContext } from '@/lib/page-cache-hooks'
import { priceLabel, productLabel, statusLabel, type PayCoreConfig, type PayCoreOrder } from '@/lib/paycore'
import { payCoreError, payCorePost, usePayCore, type PayCoreNotify } from '@/lib/use-paycore'
import PayCoreDialog from './PayCoreDialog'

const columns = [
  { width: 254, minWidth: 168, grow: 2 }, { width: 205, minWidth: 144, grow: 2 }, { width: 144, minWidth: 108 },
  { width: 184, minWidth: 110, grow: 1 }, { width: 168, minWidth: 140 }, { width: 174, minWidth: 130 },
]
const statuses = ['submitting', 'queued', 'running', 'manual_review', 'unknown', 'completed', 'failed', 'cancelled', 'closed']
const terminal = ['completed', 'failed', 'cancelled', 'closed']
const pageSize = 25
const when = (value: string, zh: boolean) => new Date(value).toLocaleString(zh ? 'zh-CN' : 'en-US', { hour12: false })

type OrderList = { orders: PayCoreOrder[]; active: number; total: number }
type Action = 'detail' | 'cancel' | 'reconcile'

export default function PayCoreOrders({ config, refresh, notify }: { config?: PayCoreConfig; refresh: number; notify: PayCoreNotify }) {
  const zh = useI18n().language === 'zh-CN'
  const visible = useContext(PageActivityContext)
  const [status, setStatus] = useState('')
  const [search, setSearch] = useState('')
  const [page, setPage] = useState(1)
  const [tick, setTick] = useState(0)
  const [busy, setBusy] = useState('')
  const [target, setTarget] = useState<{ row: PayCoreOrder; action: Action }>()
  const [task, setTask] = useState('')
  const [noOrder, setNoOrder] = useState(false)
  const [error, setError] = useState('')
  const query = new URLSearchParams({ search, status, offset: String((page - 1) * pageSize), limit: String(pageSize) })
  const list = usePayCore<OrderList>(`orders?${query}`, refresh + tick)
  const rows = list.data?.orders ?? []
  const active = list.data?.active ?? 0
  const total = list.data?.total ?? 0
  const pages = Math.max(1, Math.ceil(total / pageSize))
  const selected = rows.find(row => row.id === target?.row.id) ?? target?.row
  const canAct = (row: PayCoreOrder) => config?.configured && row.base_url === config.base_url && !terminal.includes(row.status)
  const reload = () => setTick(n => n + 1)
  useEffect(() => {
    if (!visible || !active) return
    const timer = window.setInterval(() => { if (!document.hidden) reload() }, 5000)
    return () => window.clearInterval(timer)
  }, [visible, active])
  function show(row: PayCoreOrder, action: Action) {
    setTask('')
    setNoOrder(false)
    setError('')
    setTarget({ row, action })
  }
  async function syncAll() {
    if (busy) return
    setBusy('sync')
    try {
      const { synced, failed } = await payCorePost<{ synced: number; failed: number }>('orders/sync-active')
      notify(zh ? `已同步 ${synced} 笔，失败 ${failed} 笔` : `${synced} synced, ${failed} failed`, failed ? 'error' : 'ok')
    } catch (cause) { notify(payCoreError(cause, zh), 'error') }
    finally { setBusy(''); reload() }
  }
  async function update(row: PayCoreOrder, action: 'sync' | 'cancel' | 'reconcile') {
    if (busy) return
    setBusy(String(row.id))
    setError('')
    try {
      const input = action === 'reconcile' ? { task_id: task.trim(), no_order: noOrder } : {}
      const result = await payCorePost<PayCoreOrder>(`orders/${row.id}/${action}`, input)
      notify(`${result.task_id || `#${result.id}`} · ${statusLabel(result.status, zh)}`, result.status === 'failed' ? 'error' : 'ok')
      setTarget(undefined)
    } catch (cause) {
      if (target) setError(payCoreError(cause, zh))
      else notify(payCoreError(cause, zh), 'error')
    } finally { setBusy(''); reload() }
  }
  const badge = (value: string) => <span className={`gopay-status is-${value === 'completed' ? 'success' : value === 'manual_review' ? 'unknown' : value}`}>{statusLabel(value, zh)}</span>
  return <section className="gopay-panel pc-history">
    <header><h3>{zh ? '订单记录' : 'Orders'} <small>{zh ? `${active} 笔未结束` : `${active} open`}</small></h3>
      <div className="gopay-panel-actions">
        <div className="gopay-search"><Search size={14} /><ListSearchInput placeholder={zh ? '搜索账户或单号' : 'Account or order ID'} value={search} onCommit={value => { setSearch(value); setPage(1) }} /></div>
        <select aria-label={zh ? '订单状态' : 'Order status'} value={status} onChange={event => { setStatus(event.target.value); setPage(1) }}>
          <option value="">{zh ? '全部状态' : 'All statuses'}</option><option value="active">{zh ? '未结束' : 'Open orders'}</option>
          {statuses.map(key => <option key={key} value={key}>{statusLabel(key, zh)}</option>)}
        </select>
        <Button type="button" variant="outline" size="sm" onClick={syncAll} disabled={!active || !config?.configured || Boolean(busy)}><RefreshCw className={busy === 'sync' ? 'animate-spin' : ''} size={14} />{zh ? '同步活动订单' : 'Sync open'}</Button>
      </div>
    </header>
    {list.error && <div className="gopay-warning" role="alert"><CircleAlert />{list.error}<Button size="sm" variant="outline" onClick={reload}>{zh ? '重试' : 'Retry'}</Button></div>}
    {!list.data && list.loading && <div className="gopay-loading"><Loader2 className="animate-spin" />{zh ? '加载订单…' : 'Loading…'}</div>}
    {list.data && (rows.length ? <ResizableDataTable tableKey="paycore-orders" label={zh ? '协议支付订单' : 'Protocol payment orders'} columns={columns} actions="compact"
      headers={zh ? ['账户 / 订单号', '业务 / 账单国家', '预估金额', '状态 / 说明', '创建时间', '操作'] : ['Account / Order ID', 'Product / Country', 'Estimate', 'Status / Notes', 'Created', 'Actions']}>
      <tbody>{rows.map(row => <tr key={row.id}>
        <td><strong title={row.account}>{row.account}</strong><small title={row.task_id || row.request_id}>{row.task_id || `#${row.id}`}</small></td>
        <td><span title={productLabel(row.product, zh)}>{productLabel(row.product, zh)}</span><small>{row.product.country.toUpperCase()}{row.card_masked && ` · ${row.card_masked}`}</small></td>
        <td>{priceLabel(row.price, zh)}</td>
        <td>{badge(row.status)}<small title={payCoreError(row.last_error, zh) || row.error_code}>{payCoreError(row.last_error, zh) || row.error_code}</small></td>
        <td>{when(row.created_at, zh)}</td>
        <td><RowActions label={row.task_id || `#${row.id}`} visible={3} busy={busy === String(row.id)}>
          <Button size="sm" variant="ghost" onClick={() => show(row, 'detail')}>{zh ? '详情' : 'Details'}</Button>
          {canAct(row) && Boolean(row.task_id) && <Button size="sm" variant="ghost" disabled={Boolean(busy)} onClick={() => update(row, 'sync')}>{zh ? '同步' : 'Sync'}</Button>}
          {canAct(row) && Boolean(row.task_id) && <Button size="sm" variant="ghost" disabled={Boolean(busy)} onClick={() => show(row, 'cancel')}>{zh ? '取消' : 'Cancel'}</Button>}
          {canAct(row) && row.status === 'unknown' && <Button size="sm" variant="ghost" disabled={Boolean(busy)} onClick={() => show(row, 'reconcile')}>{zh ? '核对' : 'Reconcile'}</Button>}
        </RowActions></td>
      </tr>)}</tbody>
    </ResizableDataTable> : <div className="gopay-empty"><FileText /><strong>{search || status ? (zh ? '没有匹配的订单' : 'No matching orders') : (zh ? '暂无协议支付订单' : 'No orders yet')}</strong><span>{zh ? '从本页提交的订单会保存在这里。' : 'Orders submitted here will appear in this list.'}</span></div>)}
    <footer className="pc-pages"><span>{zh ? `共 ${total} 笔` : `${total} orders`}</span>
      <Button size="sm" variant="outline" disabled={page <= 1} aria-label={zh ? '上一页' : 'Previous'} onClick={() => setPage(page - 1)}><ChevronLeft size={14} /></Button>
      <span>{page} / {pages}</span><Button size="sm" variant="outline" disabled={page >= pages} aria-label={zh ? '下一页' : 'Next'} onClick={() => setPage(page + 1)}><ChevronRight size={14} /></Button>
    </footer>
    {target && selected && <PayCoreDialog title={target.action === 'cancel' ? (zh ? '取消订单' : 'Cancel order') : target.action === 'reconcile' ? (zh ? '核对订单' : 'Reconcile order') : (zh ? '订单详情' : 'Order details')} busy={Boolean(busy)} close={() => setTarget(undefined)}>
      <dl className="pc-details">
        <dt>{zh ? '订单号' : 'Order ID'}</dt><dd>{selected.task_id || `#${selected.id}`}</dd>
        <dt>{zh ? '状态' : 'Status'}</dt><dd>{badge(selected.status)}</dd>
        <dt>{zh ? '账户' : 'Account'}</dt><dd>{selected.account}{selected.pool_id && ` · PayCore #${selected.pool_id}`}</dd>
        <dt>{zh ? '业务' : 'Product'}</dt><dd>{productLabel(selected.product, zh)} · {selected.product.country.toUpperCase()}</dd>
        <dt>{zh ? '预估金额' : 'Estimate'}</dt><dd>{priceLabel(selected.price, zh)}</dd>
        <dt>{zh ? '通道' : 'Channel'}</dt><dd>{selected.base_url}</dd>
        {selected.card_masked && <><dt>{zh ? '支付卡' : 'Card'}</dt><dd>{selected.card_masked}</dd></>}
        {selected.exit_ip && <><dt>{zh ? '出口 IP' : 'Exit IP'}</dt><dd>{selected.exit_ip}</dd></>}
        <dt>{zh ? '创建时间' : 'Created'}</dt><dd>{when(selected.created_at, zh)}</dd>
        <dt>{zh ? '执行方式' : 'Execution'}</dt><dd>{selected.auto_start ? (zh ? '确认后执行' : 'Start on confirmation') : (zh ? '仅创建订单' : 'Create only')}</dd>
        <dt>{zh ? '最近更新' : 'Updated'}</dt><dd>{when(selected.updated_at, zh)}</dd>
        {selected.error_code && <><dt>{zh ? '错误码' : 'Error code'}</dt><dd>{selected.error_code}</dd></>}
        {selected.last_error && <><dt>{zh ? '说明' : 'Note'}</dt><dd>{payCoreError(selected.last_error, zh)}</dd></>}
      </dl>
      {selected.base_url !== config?.base_url && <p className="pc-hint">{zh ? '如需同步，请先切换回原通道。' : 'Restore the original channel to sync this order.'}</p>}
      {target.action === 'cancel' && <p className="pc-hint">{zh ? '取消请求会发送至 PayCore。请以同步后的订单状态为准，已完成的交易不会退款。' : 'PayCore will confirm the outcome. Cancelling an order does not refund a completed payment.'}</p>}
      {target.action === 'reconcile' && <div className="gopay-form">
        <p className="pc-hint">{zh ? '请先在 PayCore 核对账户、业务与下单时间，再填写对应任务编号。' : 'Check the account, product and order time in PayCore before linking a task.'}</p>
        <label>{zh ? 'PayCore 任务编号' : 'PayCore task ID'}<input value={task} placeholder="TASK-YYYYMMDD-XXXXXXXXXXXX" disabled={noOrder} onChange={event => setTask(event.target.value)} /></label>
        <label className="gopay-check"><input type="checkbox" checked={noOrder} onChange={event => { setNoOrder(event.target.checked); setTask('') }} />{zh ? '已核对，PayCore 未建单且未扣款' : 'Verified no order or charge exists in PayCore'}</label>
      </div>}
      {error && <div className="gopay-warning" role="alert"><CircleAlert />{error}</div>}
      <div className="pc-actions"><Button variant="outline" disabled={Boolean(busy)} onClick={() => setTarget(undefined)}>{zh ? '关闭' : 'Close'}</Button>
        {target.action === 'cancel' && <Button variant="destructive" disabled={Boolean(busy) || !canAct(selected)} onClick={() => update(selected, 'cancel')}>{zh ? '确认取消' : 'Confirm cancellation'}</Button>}
        {target.action === 'reconcile' && <Button disabled={Boolean(busy) || (!task.trim() && !noOrder) || !canAct(selected)} onClick={() => update(selected, 'reconcile')}>{zh ? '确认核对' : 'Save reconciliation'}</Button>}
      </div>
    </PayCoreDialog>}
  </section>
}
