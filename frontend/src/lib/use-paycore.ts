import { useContext, useEffect, useState } from 'react'
import { useI18n } from './i18n-context'
import { PageActivityContext } from './page-cache-hooks'
import { apiFetch } from './utils'

export const payCorePost = <T,>(path: string, body: unknown = {}): Promise<T> =>
  apiFetch(`/payments/paycore/${path}`, { method: 'POST', body: JSON.stringify(body) })

const englishErrors: Record<string, string> = {
  'PayCore 密钥无效或没有访问权限': 'Invalid PayCore key or insufficient permissions.',
  'CARD_PLATFORM_NOT_CONFIGURED · PayCore 尚未接入卡台': 'CARD_PLATFORM_NOT_CONFIGURED · No card provider is connected to PayCore.',
  'PayCore 缺少支付卡，请填写已保存的卡 ID 或检查卡台配置': 'A card is required. Enter a saved card ID or check the PayCore card provider.',
  'PayCore 服务端尚未配置 api_v1_keys': 'Configure api_v1_keys on the PayCore service.',
  'PayCore 拒绝了请求，请检查账户状态及订单是否已更新': 'PayCore rejected the request. Check the account and order status.',
  'PayCore 地址或任务不存在': 'PayCore endpoint or task not found.',
  'PayCore 未接受请求，请核对套餐、地区、账户和支付配置': 'PayCore rejected the request. Check your plan, country, account and payment settings.',
  '无法连接 PayCore，请检查服务地址和网络': 'Cannot connect to PayCore. Check the endpoint and network.',
  'PayCore 响应格式异常，请检查 /v1 地址': 'Unexpected PayCore response. Check the /v1 endpoint.',
  '该服务不是 PayCore OpenAPI': 'The endpoint is not a PayCore OpenAPI service.',
  '请先配置 PayCore API Key': 'Configure a PayCore API key first.',
  '请输入本机 PayCore /v1 地址。其他地址请在服务端设置 PAYCORE_BASE_URL': 'Enter a local /v1 URL. Set PAYCORE_BASE_URL on the server for remote endpoints.',
  '更换地址时请重新填写密钥或明确清除旧密钥': 'Re-enter or clear the key when changing the endpoint.',
  '无法读取 PayCore 服务密钥': 'Cannot read the PayCore API key on the server.',
  '请检查 PAYCORE_BASE_URL，应为以 /v1 结尾的 PayCore 服务地址': 'Set PAYCORE_BASE_URL to a valid PayCore URL ending in /v1.',
  '该请求号已用于其他订单，请重新询价': 'This request ID has already been used. Get a new quote.',
  '报价已变动，请重新询价并确认': 'Price changed. Request a new quote and confirm it again.',
  '该账户已有未结束或待核对的订单，请先检查订单记录': 'This account already has an open order. Check your order history first.',
  '已有同步任务正在执行，请稍后刷新订单记录': 'Sync in progress. Refresh your orders shortly.',
  '已人工核对，通道未建单': 'Verified that PayCore did not create this order.',
  '请输入正确的 PayCore 任务编号': 'Enter a valid PayCore task ID.',
  '该会话缺少有效的 accessToken': 'The selected session requires a valid accessToken.',
  '会话邮箱与确认的账户不一致，请重新选择账户': 'The session email does not match. Select the account again.',
  '支付账户邮箱无效': 'Enter a valid email for the payment account.',
  'PayCore 账户已变更，请刷新并重新选择账户': 'The PayCore account changed. Refresh and select it again.',
  '提交中断，请先在 PayCore 核对': 'Submission interrupted. Check the order in PayCore.',
}

export function payCoreError(error: unknown, zh: boolean) {
  const message = error instanceof Error ? error.message : String(error ?? '')
  return zh ? message : englishErrors[message] ?? message.replace(/^PayCore 返回异常（HTTP (\d+)）$/, 'Unexpected PayCore response (HTTP $1).')
}
export type PayCoreNotify = (text: string, type?: 'ok' | 'error') => void

export function usePayCore<T>(path: string, revision: number) {
  const active = useContext(PageActivityContext)
  const zh = useI18n().language === 'zh-CN'
  const [result, setResult] = useState<{ path: string; revision: number; data?: T; error?: string }>()
  useEffect(() => {
    if (!active || !path) return
    const controller = new AbortController()
    void apiFetch(`/payments/paycore/${path}`, { signal: controller.signal }).then(
      data => { if (!controller.signal.aborted) setResult({ path, revision, data }) },
      error => { if (!controller.signal.aborted) setResult({ path, revision, error: payCoreError(error, true) }) },
    )
    return () => controller.abort()
  }, [active, path, revision])
  const current = path && result?.path === path ? result : undefined
  return { data: current?.data, error: current?.error && payCoreError(current.error, zh), loading: Boolean(path) && current?.revision !== revision }
}
