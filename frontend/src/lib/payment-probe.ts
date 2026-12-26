const methodLabels: Record<string, string> = {
  paypal: "PayPal", card: "Card", link: "Link", gcash: "GCash", gopay: "GoPay", kakao_pay: "Kakao Pay",
  nicepay: "Nicepay", ideal: "iDEAL", momo: "MoMo", twint: "TWINT", pix: "PIX", upi: "UPI", paynow: "PayNow",
  grabpay: "GrabPay", fpx: "FPX", promptpay: "PromptPay", paypay: "PayPay", konbini: "Konbini",
  boleto: "Boleto", blik: "BLIK", p24: "P24", mb_way: "MB WAY",
};

export function paymentMethodLabel(value: unknown) {
  const key = String(value || "").trim().toLowerCase();
  return Object.hasOwn(methodLabels, key) ? methodLabels[key] : key;
}

function labels(raw: unknown) {
  return Array.isArray(raw) ? [...new Set(raw.filter(item => typeof item === "string").map(paymentMethodLabel).filter(Boolean))] : [];
}

type CountryResult = {
  classification?: string;
  conclusive?: boolean;
  decision?: string;
  egress_country?: string;
  egress_verified?: boolean;
  methods?: unknown;
  previous_methods?: unknown;
  method_results?: Record<string, { raw_methods?: string[]; evidence_sources?: string[] }>;
  currency?: string;
  checkout_kind?: string;
  error?: string;
};

export function paymentProbeRows(results: Record<string, CountryResult> | null | undefined) {
  return Object.entries(results ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([country, data]) => {
    const detail = data ?? {};
    const available = labels(detail.methods);
    const exit = detail.egress_verified ? detail.egress_country : undefined;
    const failed = detail.error || ["probe_failed", "egress_denied", "auth_invalid"].includes(detail.classification ?? "");
    const confirmed = detail.classification === "eligible" && detail.conclusive && exit === country && available.length;
    const state = failed ? "failed" : confirmed ? "eligible" : !detail.classification && available.length ? "legacy" : "unknown";
    const evidence = Object.entries(detail.method_results ?? {}).map(([method, row]) => ({
      label: paymentMethodLabel(method),
      raw: Array.isArray(row?.raw_methods) ? row.raw_methods.join(", ") : "",
      sources: Array.isArray(row?.evidence_sources) ? row.evidence_sources.join(", ") : "",
    }));
    return {
      country, exit, state, currency: detail.currency, kind: detail.checkout_kind, error: detail.error,
      decision: detail.decision, methods: state === "eligible" ? available : [], evidence,
      previous: state === "legacy" || (failed && available.length) ? available : labels(detail.previous_methods),
    };
  });
}
