export const freePlusCampaign = "plus-1-month-free";
export const checkoutPlans = [
  { value: "plus", label: "Plus", hint: "个人订阅" },
  { value: "pro", label: "Pro", hint: "专业计划" },
  { value: "team", label: "Team", hint: "工作空间" },
] as const;

export type CheckoutPlan = typeof checkoutPlans[number]["value"];
export type CheckoutProvider = { value: string; label: string; hint: string; country: string; currency: string };
export type CheckoutConfig = {
  plan: CheckoutPlan;
  linkType: string;
  hostedLinkMode: "short" | "long";
  country: string;
  currency: string;
  retryCount: number;
  concurrency: number;
  usePromo: boolean;
  promoCampaign: string;
  promoCountry: string;
  useTeamCode: boolean;
  promoCode: string;
  workspaceName: string;
  workspaceId: string;
  seatQuantity: number;
  priceInterval: "month" | "year";
  idealBank: string;
  pixTaxID: string;
  pixAutoKind: string;
};

export function initialCheckoutConfig(saved: Partial<CheckoutConfig>): CheckoutConfig {
  const plan = saved.plan === "pro" || saved.plan === "team" ? saved.plan : "plus";
  return {
    plan,
    linkType: plan === "plus" && saved.plan === "plus" && saved.linkType ? saved.linkType : "hosted",
    hostedLinkMode: saved.hostedLinkMode === "long" ? "long" : "short",
    country: saved.country || "US",
    currency: saved.currency || "USD",
    retryCount: Number.isInteger(saved.retryCount) ? Math.max(0, Math.min(50, saved.retryCount!)) : 10,
    concurrency: Number.isInteger(saved.concurrency) && saved.concurrency! > 0 ? saved.concurrency! : 3,
    usePromo: saved.usePromo ?? true,
    promoCampaign: saved.promoCampaign?.trim() || freePlusCampaign,
    promoCountry: saved.promoCountry || "",
    useTeamCode: saved.useTeamCode ?? false,
    promoCode: saved.promoCode || "",
    workspaceName: saved.workspaceName ?? "Codex Workspace",
    workspaceId: saved.workspaceId || "",
    seatQuantity: Math.max(1, Math.trunc(saved.seatQuantity || 1)),
    priceInterval: saved.priceInterval === "year" ? "year" : "month",
    idealBank: saved.idealBank || "",
    pixTaxID: saved.pixTaxID || "",
    pixAutoKind: saved.pixAutoKind || "cpf",
  };
}

export function checkoutPools(checkout: string, promotion: string) {
  const first = checkout.trim();
  const second = promotion.trim();
  return { checkout: first || second, promotion: second || first };
}

export function checkoutPaymentParams(config: CheckoutConfig) {
  const { plan, country, currency, retryCount, concurrency } = config;
  const path = plan === "plus" ? config.linkType : "hosted";
  const promo = plan === "plus" && config.usePromo;
  return {
    plan, link_type: path, country, currency, retry_count: retryCount, concurrency, use_promo: promo,
    ...(path === "hosted" && { hosted_link_mode: config.hostedLinkMode }),
    ...(promo && {
      promo_campaign: config.promoCampaign.trim() || freePlusCampaign,
      promo_country: path === "gcash" ? "PH" : config.promoCountry,
    }),
    ...(plan === "team" && {
      workspace_name: config.workspaceName.trim(),
      ...(config.workspaceId.trim() && { workspace_id: config.workspaceId.trim() }),
      seat_quantity: config.seatQuantity, price_interval: config.priceInterval,
      ...(config.useTeamCode && config.promoCode.trim() && { promo_code: config.promoCode.trim() }),
    }),
    ...(path === "ideal" && { ideal_bank: config.idealBank }),
    ...(path === "pix" && { pix_tax_id: config.pixTaxID, pix_auto_kind: config.pixAutoKind }),
  };
}
