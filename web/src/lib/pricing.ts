/**
 * Frontend pricing helpers matching backend internal/xianyu/ai_cs_guard.go & price_suggest.go.
 */

function roundUpCents(v: number): number {
  if (!Number.isFinite(v) || v <= 0) return 0
  return Math.ceil(v * 100 - 1e-9) / 100
}

/**
 * Computes the AI bargaining & profit floor derived from upstream cost and minimum net profit:
 *   floor = ceil_cents(max(cost * 1.15, cost + max(0, minProfit)))
 * Returns null when cost is missing or <= 0.
 */
export function computeProfitFloor(
  cost?: number | null,
  minProfit?: number | null
): number | null {
  if (cost === null || cost === undefined || !Number.isFinite(cost) || cost <= 0) {
    return null
  }
  const cleanProfit =
    minProfit !== null && minProfit !== undefined && Number.isFinite(minProfit) && minProfit > 0
      ? minProfit
      : 0
  return roundUpCents(Math.max(cost * 1.15, cost + cleanProfit))
}

/**
 * Rounds price p to a Xianyu-friendly price ending in .9 (or nearest 0.1 when p < 3).
 */
export function roundToNearest9(p: number): number {
  if (!Number.isFinite(p) || p <= 0) return 0
  if (p < 3.0) {
    return Math.round(p * 10) / 10
  }
  const fl = Math.floor(p)
  const lower = fl - 0.1
  const upper = fl + 0.9
  if (lower < 0.9) {
    return Math.round(upper * 10) / 10
  }
  if (Math.abs(p - lower) < Math.abs(upper - p)) {
    return Math.round(lower * 10) / 10
  }
  return Math.round(upper * 10) / 10
}

/**
 * Rounds price p up to the nearest value ending in .9 that is >= p (or nearest 0.1 up when p < 3).
 */
export function roundUpTo9(p: number): number {
  if (!Number.isFinite(p) || p <= 0) return 0.9
  if (p < 3.0) {
    return Math.ceil(p * 10 - 1e-9) / 10
  }
  return Math.round((Math.ceil(p - 0.9 - 1e-9) + 0.9) * 10) / 10
}
