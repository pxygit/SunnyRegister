import { useEffect, useRef, useState } from "react";
import { Activity, Check, CircleAlert, CircleCheck, Loader2, Play, UserRound, UsersRound, Zap } from "lucide-react";
import { Button } from "@/components/ui/button";
import { apiFetch } from "@/lib/utils";
import { checkoutPlans, checkoutPools, freePlusCampaign, type CheckoutConfig, type CheckoutPlan, type CheckoutProvider } from "@/lib/checkout-config";

const field = "h-9 w-full rounded-lg border border-[var(--border)] px-2.5 text-sm! text-[var(--text-primary)] disabled:cursor-not-allowed disabled:opacity-55";
const label = "mb-1.5 block text-xs font-medium text-[var(--text-secondary)]";
const section = "col-span-full min-w-0 rounded-2xl border border-[var(--border)] p-5";
const regionNames = new Intl.DisplayNames(["zh-CN"], { type: "region" });
const planIcon = { plus: UserRound, pro: Zap, team: UsersRound };

function choice(active: boolean) {
  return `min-w-0 rounded-xl border px-2 py-2 text-left transition-colors sm:px-3 ${active
    ? "border-[var(--accent)] bg-[var(--accent)]/10 text-[var(--accent-strong)]"
    : "border-[var(--border)] hover:border-[var(--accent)]/60 hover:bg-[var(--bg-hover)]"}`;
}

function ProxyCheck({ name, pool }: { name: string; pool: string }) {
  const [result, setResult] = useState<{ ok: boolean; message: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  useEffect(() => () => request.current?.abort(), []);
  async function check() {
    const controller = new AbortController();
    request.current = controller;
    setBusy(true);
    setResult(null);
    try {
      const data = await apiFetch("/sunny/checkout/proxy-check", {
        method: "POST", signal: controller.signal, body: JSON.stringify({ pool }),
      });
      const country = data.country ? `${regionNames.of(data.country)} (${data.country})` : "国家未识别";
      setResult({ ok: data.ok, message: data.ok ? `可用 · ${data.latency_ms} ms · ${country}` : "不可用 · 连接失败或超时" });
    } catch (error) {
      if (!controller.signal.aborted) setResult({ ok: false, message: error instanceof Error ? error.message : String(error) });
    } finally {
      setBusy(false);
    }
  }
  return <div className="flex min-w-0 flex-wrap items-center justify-end gap-2">
    {result && <span role="status" className={`inline-flex items-center gap-1 text-xs ${result.ok ? "text-emerald-600 dark:text-emerald-400" : "text-red-500"}`}>
      {result.ok ? <CircleCheck size={14} /> : <CircleAlert size={14} />}{result.message}
    </span>}
    <Button type="button" variant="outline" size="sm" aria-label={`检测 ${name} 代理池`} disabled={busy || !pool} onClick={() => void check()}>
      {busy ? <Loader2 size={14} className="animate-spin" /> : <Activity size={14} />}<span className="text-xs">{busy ? "检测中" : "随机检测"}</span>
    </Button>
  </div>;
}

function ProxyField({ name, value, pool, onChange }: { name: string; value: string; pool: string; onChange: (value: string) => void }) {
  const id = `checkout-pool-${name}`;
  return <div className="min-w-0">
    <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
      <label htmlFor={id} className="text-sm font-semibold">{name} 代理池</label>
      <ProxyCheck key={pool} name={name} pool={pool} />
    </div>
    <textarea id={id} rows={3} className="block min-h-20 w-full rounded-lg border border-[var(--border)] p-3 text-sm!" value={value}
      onChange={event => onChange(event.target.value)} placeholder={pool && !value.trim() ? `已复用 ${name === "Checkout" ? "Promotion" : "Checkout"} 代理池` : "每行一个代理，支持 HTTP、HTTPS、SOCKS5"} />
  </div>;
}

type SettingsProps = {
  config: CheckoutConfig;
  onChange: (changes: Partial<CheckoutConfig>) => void;
  providers: CheckoutProvider[];
  countries: Record<string, string>;
  countryNames: Record<string, string>;
  checkout: string;
  promotion: string;
  onCheckout: (value: string) => void;
  onPromotion: (value: string) => void;
  busy: boolean;
  selectedCount: number;
  onStart: () => void;
};

type PaymentProps = Pick<SettingsProps, "config" | "onChange">;

function HostedModes({ config, onChange }: PaymentProps) {
  const compact = config.plan === "plus";
  return <div role="group" aria-label="Hosted 提链模式" className={`grid grid-cols-2 gap-1 ${compact ? "mt-1" : "rounded-lg border border-[var(--border)] bg-[var(--bg-pane)] p-1"}`}>
    {(["short", "long"] as const).map(mode => {
      const active = config.linkType === "hosted" && config.hostedLinkMode === mode;
      return <button key={mode} type="button" aria-pressed={active}
        title={mode === "short" ? "需登录对应账户使用" : "可在未登录的浏览器中使用"}
        className={`whitespace-nowrap rounded-md text-center font-medium! transition-colors ${compact ? "py-1.5 text-xs!" : "px-3 py-1.5 text-sm!"} ${active ? "bg-[var(--accent)] text-white" : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"}`}
        onClick={() => onChange({ linkType: "hosted", hostedLinkMode: mode })}>
        {mode === "short" ? "提取短链" : "提取长链"}
      </button>;
    })}
  </div>;
}

function PaymentMethods({ config, providers, onChange }: PaymentProps & Pick<SettingsProps, "providers">) {
  if (config.plan !== "plus") return <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
    <h3 className="text-sm font-semibold">Hosted 官方支付</h3>
    <HostedModes config={config} onChange={onChange} />
    <span className="text-xs text-[var(--text-muted)]">{config.hostedLinkMode === "short" ? "需登录对应账户使用" : "可在未登录的浏览器中使用"}</span>
  </div>;
  function selectProvider(item: CheckoutProvider, changes: Partial<CheckoutConfig> = {}) {
    if (item.value === config.linkType) return onChange(changes);
    onChange({ linkType: item.value, country: item.country, currency: item.currency, promoCountry: item.value === "ph_short" ? "" : item.country, ...changes });
  }
  return <fieldset className="min-w-0">
    <legend className="mb-2 text-sm font-semibold">支付方式</legend>
    <div className="checkout-provider-options grid auto-rows-fr grid-cols-2 gap-2 @min-[440px]:grid-cols-3 @min-[600px]:grid-cols-4 @min-[900px]:grid-cols-6">
      {providers.map(item => {
        const active = config.linkType === item.value;
        if (item.value === "hosted") return <div key={item.value} className={choice(active)}>
          <button type="button" className="block w-full text-left text-sm! font-semibold!" aria-pressed={active} onClick={() => selectProvider(item)}>Hosted</button>
          <HostedModes config={config} onChange={changes => selectProvider(item, changes)} />
        </div>;
        return <button key={item.value} type="button" aria-pressed={active} className={choice(active)} onClick={() => selectProvider(item)}>
          <span className="flex items-center justify-between text-sm font-semibold">{item.label}{active && <Check size={16} />}</span>
          <small className="mt-1 block text-xs text-[var(--text-muted)]">{item.hint}</small>
        </button>;
      })}
    </div>
  </fieldset>;
}

function WorkspaceFields({ config, onChange }: PaymentProps) {
  return <fieldset className="min-w-0">
    <legend className="mb-2 text-sm font-semibold">空间配置</legend>
    <div className="grid grid-cols-2 gap-3 @min-[600px]:grid-cols-[2fr_2fr_1fr_1fr]">
      <label className="col-span-2 @min-[400px]:col-span-1"><span className={label}>空间名称</span>
        <input className={field} required maxLength={80} value={config.workspaceName} onChange={event => onChange({ workspaceName: event.target.value })} />
      </label>
      <label className="col-span-2 @min-[400px]:col-span-1"><span className={label}>空间 ID（选填）</span>
        <input className={field} maxLength={120} value={config.workspaceId} onChange={event => onChange({ workspaceId: event.target.value })} placeholder="已有空间 ID" />
      </label>
      <label><span className={label}>席位数</span>
        <input className={field} type="number" min={1} required value={config.seatQuantity || ""} onChange={event => onChange({ seatQuantity: Number(event.target.value) })} />
      </label>
      <label><span className={label}>计费周期</span>
        <select className={field} value={config.priceInterval} onChange={event => onChange({ priceInterval: event.target.value === "year" ? "year" : "month" })}>
          <option value="month">按月</option><option value="year">按年</option>
        </select>
      </label>
    </div>
  </fieldset>;
}

function PromotionField({ config, onChange }: PaymentProps) {
  const team = config.plan === "team";
  const enabled = team ? config.useTeamCode : config.usePromo;
  const title = team ? "Team 优惠码" : "优惠配置";
  const id = team ? "checkout-team-code" : "checkout-plus-campaign";
  function toggle() {
    if (team) onChange({ useTeamCode: !enabled });
    else onChange({ usePromo: !enabled, promoCampaign: config.promoCampaign.trim() || freePlusCampaign });
  }
  return <div className="min-w-0">
    <div className="mb-1.5 flex items-center gap-2">
      <label htmlFor={id} className="text-sm font-semibold">{title}</label>
      <button type="button" className={`sr-switch-only ${enabled ? "on" : ""}`} role="switch" aria-label={title} aria-checked={enabled} onClick={toggle}><span /></button>
      <span className="text-xs text-[var(--text-muted)]">{enabled ? "已启用" : "已停用"}</span>
    </div>
    <input id={id} className={field} disabled={!enabled} required={team && enabled} autoComplete="off"
      placeholder={team ? "输入 Team 优惠码" : freePlusCampaign} value={team ? config.promoCode : config.promoCampaign}
      onChange={event => onChange(team ? { promoCode: event.target.value } : { promoCampaign: event.target.value })} />
  </div>;
}

function BillingFields({ config, countries, countryNames, onChange }: PaymentProps & Pick<SettingsProps, "countries" | "countryNames">) {
  const plus = config.plan === "plus";
  const options = Object.keys(countries).map(key => <option key={key} value={key}>{key} · {countryNames[key] || key}</option>);
  return <fieldset className="min-w-0">
    <legend className="mb-1.5 text-sm font-semibold">账单地区</legend>
    <div className={`grid grid-cols-[3fr_2fr] gap-3 ${plus ? "@min-[410px]:grid-cols-[1.3fr_0.8fr_1.5fr]" : ""}`}>
      <label><span className={label}>国家 / 地区</span>
        <select className={field} value={config.country} onChange={event => onChange({ country: event.target.value, currency: countries[event.target.value] })}>{options}</select>
      </label>
      <label><span className={label}>币种</span>
        <select className={field} value={config.currency} onChange={event => onChange({ currency: event.target.value })}>
          {Array.from(new Set(Object.values(countries))).map(value => <option key={value}>{value}</option>)}
        </select>
      </label>
      {plus && <label className="col-span-2 @min-[410px]:col-span-1"><span className={label}>Promotion 国家 / 地区</span>
        <select className={field} disabled={!config.usePromo || config.linkType === "gcash"} value={config.linkType === "gcash" ? "PH" : config.promoCountry} onChange={event => onChange({ promoCountry: event.target.value })}>
          <option value="">按支付方式默认</option>{options}{!countries.TR && <option value="TR">TR · 土耳其</option>}
        </select>
      </label>}
    </div>
  </fieldset>;
}

type PlanSelection = Pick<CheckoutConfig, "linkType" | "country" | "currency" | "hostedLinkMode">;

export function CheckoutSettings({ config, onChange, checkout, promotion, onCheckout, onPromotion, providers, countries, countryNames, busy, selectedCount, onStart }: SettingsProps) {
  const { plan, linkType, country, currency, hostedLinkMode } = config;
  const pools = checkoutPools(checkout, promotion);
  const selections = useRef<Partial<Record<CheckoutPlan, PlanSelection>>>({});
  function selectPlan(next: CheckoutPlan) {
    if (next === plan) return;
    selections.current[plan] = { linkType, country, currency, hostedLinkMode };
    onChange({ plan: next, linkType: "hosted", ...selections.current[next] });
  }
  return <>
    <section className={section} aria-label="代理池">
      <div className="grid gap-4 md:grid-cols-2">
        <ProxyField name="Checkout" value={checkout} pool={pools.checkout} onChange={onCheckout} />
        <ProxyField name="Promotion" value={promotion} pool={pools.promotion} onChange={onPromotion} />
      </div>
      <p className="mt-2.5 text-xs leading-5 text-[var(--text-muted)]">每池最多 500 条。只填一个池时，两边共用该池。每次随机检测一条代理。
        {linkType === "gcash" && " GCash 使用菲律宾代理，优先使用 Checkout 池。"}
      </p>
    </section>
    <section className={section}>
      <h2 className="mb-3">订阅方案</h2>
      <div className="grid grid-cols-3 gap-2 sm:gap-3" role="group" aria-label="订阅方案">
        {checkoutPlans.map(item => {
          const Icon = planIcon[item.value];
          const active = item.value === plan;
          return <button key={item.value} type="button" aria-pressed={active} className={`${choice(active)} flex flex-wrap items-center gap-x-2 gap-y-1 sm:py-3`} onClick={() => selectPlan(item.value)}>
            <Icon size={17} className="hidden sm:block" />
            <b className="text-sm">{item.label}</b>
            <small className="order-last w-full text-xs text-[var(--text-muted)] sm:order-none sm:w-auto">{item.hint}</small>
            {active && <Check className="ml-auto" size={15} />}
          </button>;
        })}
      </div>
    </section>
    <section aria-label="支付配置" className="@container min-w-0 p-4 lg:p-5">
      <h2 className="mb-3">支付配置</h2>
      <form className="space-y-3" onSubmit={event => { event.preventDefault(); onStart(); }}>
        {plan === "team" && <WorkspaceFields config={config} onChange={onChange} />}
        <PaymentMethods config={config} onChange={onChange} providers={providers} />
        {linkType === "ideal" && <label className="block max-w-sm"><span className={label}>iDEAL 银行</span>
          <select className={field} value={config.idealBank} onChange={event => onChange({ idealBank: event.target.value })}><option value="">在 iDEAL 支付页面选择</option></select>
        </label>}
        {linkType === "pix" && <div className="grid gap-3 @min-[410px]:grid-cols-2">
          <label><span className={label}>PIX 证件类型</span><select className={field} value={config.pixAutoKind} onChange={event => onChange({ pixAutoKind: event.target.value })}>
            <option value="cpf">主要生成 CPF</option><option value="mixed">CPF / CNPJ 交替</option><option value="cnpj">仅生成 CNPJ</option>
          </select></label>
          <label><span className={label}>固定 CPF / CNPJ（选填）</span><input className={field} value={config.pixTaxID} onChange={event => onChange({ pixTaxID: event.target.value })} /></label>
        </div>}
        <div className={`grid items-end gap-3 ${plan === "plus" ? "@min-[640px]:grid-cols-[2fr_1fr]" : plan === "team" ? "@min-[510px]:grid-cols-[minmax(200px,1fr)_1.6fr]" : ""}`}>
          {plan === "team" && <PromotionField config={config} onChange={onChange} />}
          <BillingFields config={config} onChange={onChange} countries={countries} countryNames={countryNames} />
          {plan === "plus" && <PromotionField config={config} onChange={onChange} />}
        </div>
        <div className="grid grid-cols-2 items-end gap-3 border-t border-[var(--border)] pt-3 @min-[410px]:grid-cols-[6rem_5rem_1fr]">
          <label><span className={label}>失败重试次数</span>
            <input className={field} type="number" min={0} max={50} required value={config.retryCount} onChange={event => onChange({ retryCount: Number(event.target.value) })} />
          </label>
          <label><span className={label}>提链并发</span>
            <input className={field} type="number" min={1} required value={config.concurrency || ""} onChange={event => onChange({ concurrency: Number(event.target.value) })} />
          </label>
          <div className="col-span-full flex flex-wrap items-center justify-between gap-2 @min-[410px]:col-span-1 @min-[410px]:justify-end">
            <span className="text-xs text-[var(--text-muted)]">{selectedCount ? `已选 ${selectedCount} 个账户` : "请在下方选择账户"}</span>
            <Button className="h-9 px-3 text-sm!" type="submit" disabled={busy || !selectedCount}>
              {busy ? <Loader2 size={16} className="animate-spin" /> : <Play size={16} />}{busy ? "提链中..." : "开始提链"}
            </Button>
          </div>
        </div>
      </form>
    </section>
  </>;
}
