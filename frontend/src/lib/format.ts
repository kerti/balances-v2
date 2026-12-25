// Display formatting for currencies, dates, year-months, and decimal numbers.
// Locale-aware via i18next's active language (ADR-0026); helpers accept an
// optional locale override for tests and non-React call sites.
//
// JPY, KRW and VND display with no decimals; every other currency, IDR included,
// with 2 (ADR-0056 §4: ISO 4217 gives IDR 2 minor units and banks state cents).
// The amount comes in as a string for precision; for display we convert
// through Number which is fine at household scale but would need a decimal
// library if we ever did arithmetic on these values in the frontend (don't —
// let the backend compute).
//
// Reactivity note: in React code, the surrounding component should call
// useTranslation() (which subscribes to language changes) so a locale switch
// triggers a rerender and the format helpers below see the new language. Pure
// call sites that read i18n.language directly will not re-evaluate on a
// language change without an outer trigger.
import i18n from "@/i18n";
import { SUPPORTED_LOCALES, type Locale } from "@/i18n";

const NO_DECIMAL_CURRENCIES = new Set(["JPY", "KRW", "VND"]);

// How currencies are labelled (#832). A multi-currency household sees ISO codes
// everywhere ("IDR", "USD"), so amounts in different currencies can't be confused
// ("$" alone is ambiguous). A single-currency household sees the locale's own
// symbol ("Rp" in id-ID). App sets this from the session before rendering.
export type CurrencyDisplay = "symbol" | "code";
let currencyDisplay: CurrencyDisplay = "symbol";

export function setCurrencyDisplay(display: CurrencyDisplay): void {
  currencyDisplay = display;
}

// The number of minor units a currency displays and accepts on entry.
export function currencyDecimals(currency: string): number {
  return NO_DECIMAL_CURRENCIES.has(currency) ? 0 : 2;
}

// Active locale at the moment of the call, as the supported BCP47 string.
// We accept anything i18next hands back (it may be a region-stripped base like
// 'en' or 'id' after load: 'languageOnly' resolution) and project it onto the
// supported set — Intl is fine with either form, but the call surface stays
// regular.
function activeLocale(): Locale {
  const raw = i18n.language || "en-GB";
  if ((SUPPORTED_LOCALES as readonly string[]).includes(raw)) {
    return raw as Locale;
  }
  const base = raw.split("-")[0];
  return base === "id" ? "id-ID" : "en-GB";
}

function resolve(locale: Locale | undefined): Locale {
  return locale ?? activeLocale();
}

export function formatCurrency(amount: string, currency: string, locale?: Locale): string {
  const n = Number(amount);
  if (Number.isNaN(n)) return amount;
  const decimals = currencyDecimals(currency);
  return new Intl.NumberFormat(resolve(locale), {
    style: "currency",
    currency,
    currencyDisplay,
    minimumFractionDigits: decimals,
    maximumFractionDigits: decimals,
  }).format(n);
}

// formatCurrencyParts splits a currency render into its symbol and its number
// so a caller can lay them out in separate columns — the symbol left-aligned,
// the number right-aligned — instead of the single ragged string formatCurrency
// returns. Same locale + per-currency decimal rules as formatCurrency. `value`
// is null when the amount isn't a finite number (the caller shows a placeholder);
// `symbol` is always resolved (from a formatted zero) so it can head the column
// even before a value exists.
export function formatCurrencyParts(
  amount: string,
  currency: string,
  locale?: Locale,
): { symbol: string; value: string | null } {
  const decimals = currencyDecimals(currency);
  const fmt = new Intl.NumberFormat(resolve(locale), {
    style: "currency",
    currency,
    currencyDisplay,
    minimumFractionDigits: decimals,
    maximumFractionDigits: decimals,
  });
  const symbol = fmt
    .formatToParts(0)
    .filter((p) => p.type === "currency")
    .map((p) => p.value)
    .join("");
  const n = Number(amount);
  if (amount.trim() === "" || Number.isNaN(n)) return { symbol, value: null };
  const value = fmt
    .formatToParts(n)
    .filter((p) => p.type !== "currency" && p.type !== "literal")
    .map((p) => p.value)
    .join("");
  return { symbol, value };
}

// "2024-05-01T00:00:00Z" → en: "May 2024", id: "Mei 2024"
export function formatYearMonth(iso: string, locale?: Locale): string {
  const d = new Date(iso);
  return d.toLocaleDateString(resolve(locale), {
    year: "numeric",
    month: "long",
  });
}

// "2024-05-15T00:00:00Z" → en: "15 May 2024", id: "15 Mei 2024"
export function formatDate(iso: string, locale?: Locale): string {
  return new Date(iso)
    .toLocaleDateString(resolve(locale), {
      day: "numeric",
      month: "short",
      year: "numeric",
    })
    .replace(/\bSept\b/, "Sep");
}

// "2024-05-15T14:30:00Z" → en: "15 May 2024, 14:30", id: "15 Mei 2024, 14.30"
export function formatDateTime(iso: string, locale?: Locale): string {
  return new Date(iso)
    .toLocaleString(resolve(locale), {
      day: "numeric",
      month: "short",
      year: "numeric",
      hour: "2-digit",
      minute: "2-digit",
    })
    .replace(/\bSept\b/, "Sep");
}

// Short month label. Intl's en-GB renders September as "Sept"; every en short
// month is three letters here, so that one spelling is overridden. Bahasa is
// left to Intl. `year` picks the suffix: "2-digit" -> "Sep 24", "numeric" ->
// "Sep 2024", omitted -> bare "Sep". Every short-month label goes through this.
export function formatShortMonth(d: Date, locale?: Locale, year?: "2-digit" | "numeric"): string {
  const opts: Intl.DateTimeFormatOptions = year ? { month: "short", year } : { month: "short" };
  return d.toLocaleDateString(resolve(locale), opts).replace(/\bSept\b/, "Sep");
}

// Compact month + 2-digit year for chart axis ticks. en: "May 24",
// id: "Mei 24". Optimised for narrow ticks — use formatYearMonth for body
// copy and formatDate where the day matters.
export function formatChartMonth(d: Date, locale?: Locale): string {
  return formatShortMonth(d, locale, "2-digit");
}

// Short month + numeric year. en: "May 2024", id: "Mei 2024". Used by the
// maturity helper for "Matures May 2024" copy where the long month name of
// formatYearMonth would crowd the row.
export function formatShortYearMonth(d: Date, locale?: Locale): string {
  return formatShortMonth(d, locale, "numeric");
}

// Locale-aware decimal number, no currency. en: "12,345.67"; id: "12.345,67".
// Used for FX-rate display in the Dashboard.
export function formatNumber(value: number | string, locale?: Locale): string {
  const n = typeof value === "number" ? value : Number(value);
  if (!Number.isFinite(n)) return String(value);
  return new Intl.NumberFormat(resolve(locale)).format(n);
}

// Compact-notation number for chart Y-axis ticks. en: "1.5K", "2.3M";
// id: "1,5 rb", "2,3 jt" (Intl emits the locale-native compact units).
export function formatCompactNumber(value: number, locale?: Locale, fractionDigits = 1): string {
  return new Intl.NumberFormat(resolve(locale), {
    notation: "compact",
    maximumFractionDigits: fractionDigits,
  }).format(value);
}

// compactTickFormatter formats a Y axis's known ticks with the fewest decimals
// (1–3) that keep every label distinct: on a narrow range one decimal rounds
// neighbours together ("1.6K, 1.6K").
export function compactTickFormatter(ticks: number[], locale?: Locale): (v: number) => string {
  let digits = 1;
  while (
    digits < 3 &&
    new Set(ticks.map((t) => formatCompactNumber(t, locale, digits))).size < ticks.length
  ) {
    digits++;
  }
  return (v) => formatCompactNumber(v, locale, digits);
}

// formatSignedPercent renders a signed percentage with an explicit "+" or "−"
// (a real minus sign) and fixed decimals, in the locale's separators: a P/L or
// appreciation figure reads "+3.50%" in en and "+3,50%" in id (#932).
// "3.5"  -> "+3.50%"
// "-2"   -> "−2.00%"
// "0"    -> "0.00%"
export function formatSignedPercent(value: number | string, locale?: Locale, digits = 2): string {
  const n = typeof value === "number" ? value : Number(value);
  if (!Number.isFinite(n)) return String(value);
  const sign = n > 0 ? "+" : n < 0 ? "−" : "";
  return `${sign}${formatPercent(Math.abs(n), locale, digits)}`;
}

// formatPercent renders a percentage with fixed decimals (2 by default) and no
// forced "+" on positives (unlike formatSignedPercent): normal inflation reads as
// "3.50%", deflation carries the Intl minus ("-2.00%"). Locale-aware separators
// to match formatNumber (the app's numeric display standard) — "3,50%" under
// id-ID. Never build a percentage with `toFixed`: it always prints ".".
export function formatPercent(value: number | string, locale?: Locale, digits = 2): string {
  const n = typeof value === "number" ? value : Number(value);
  if (!Number.isFinite(n)) return String(value);
  const num = new Intl.NumberFormat(resolve(locale), {
    minimumFractionDigits: digits,
    maximumFractionDigits: digits,
  }).format(n);
  return `${num}%`;
}

// roundToCurrency rounds a decimal-string amount to the precision the currency
// displays at — 0 dp for JPY/KRW/VND, 2 dp for everything else, IDR included
// (ADR-0056 §4). Used when pasting a computed suggestion (e.g. the revaluation
// helper) into a snapshot amount input, so the field shows "19493588.69" for IDR
// rather than the helper's raw 4dp "19493588.6896", and to show a carried-forward
// bulk-entry amount at the currency's minor units. It goes through Number, so it
// is for display and form seeds, never for a value that is stored or summed.
// Returns the input unchanged on NaN. Locale-agnostic — outputs a raw decimal
// string, never with thousand separators (this is for form input values, not
// for display).
export function roundToCurrency(amount: string, currency: string): string {
  const n = Number(amount);
  if (!Number.isFinite(n)) return amount;
  const decimals = currencyDecimals(currency);
  const f = Math.pow(10, decimals);
  return (Math.round(n * f) / f).toFixed(decimals);
}

// The locale's digit-grouping and decimal marks. en-GB: "," and "."; id-ID:
// "." and ",".
export function numberSeparators(locale?: Locale): { group: string; decimal: string } {
  const parts = new Intl.NumberFormat(resolve(locale)).formatToParts(1234.5);
  return {
    group: parts.find((p) => p.type === "group")?.value ?? ",",
    decimal: parts.find((p) => p.type === "decimal")?.value ?? ".",
  };
}

// groupCanonical renders a canonical decimal string ("48500000.50") in the
// locale's marks ("48,500,000.50" / "48.500.000,50") without going through
// Number, so a 20-digit figure is never rounded. A trailing "." stays, so a
// half-typed figure reads back as typed (ADR-0056).
export function groupCanonical(canonical: string, locale?: Locale): string {
  const { group, decimal } = numberSeparators(locale);
  const dot = canonical.indexOf(".");
  const int = dot === -1 ? canonical : canonical.slice(0, dot);
  const grouped = int.replace(/\B(?=(\d{3})+(?!\d))/g, group);
  return dot === -1 ? grouped : grouped + decimal + canonical.slice(dot + 1);
}

// A stored quantity (NUMERIC(20,8), e.g. "1500.12345678" or "10.00000000") as
// the app shows it: grouped in the locale, trailing zeros past the last
// significant place dropped, never rounded ("1,500.12345678", "10"). String
// work only, so no place is lost to Number (#801).
export function formatQuantity(stored: string, locale?: Locale): string {
  const trimmed = stored.includes(".") ? stored.replace(/\.?0+$/, "") : stored;
  return groupCanonical(trimmed, locale);
}

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

// parseLocaleNumber is the strict reader for pasted text (ADR-0056 §3): it
// accepts the locale's grouping and decimal marks, with grouping valid only in
// correct groups of three, and strips a currency symbol or code and spaces.
// Returns the canonical decimal string ("48500000.50"), or null for anything
// else. A leading minus (hyphen or U+2212) is read only with allowNegative.
export function parseLocaleNumber(
  text: string,
  locale?: Locale,
  { allowNegative = false }: { allowNegative?: boolean } = {},
): string | null {
  const { group, decimal } = numberSeparators(locale);
  let s = text
    .replace(/\s/gu, "")
    .replace(/^[\p{L}\p{Sc}]+/u, "")
    .replace(/[\p{L}\p{Sc}]+$/u, "");
  const negative = /^[-\u2212]/.test(s);
  if (negative) {
    if (!allowNegative) return null;
    s = s.slice(1);
  }
  const g = escapeRegExp(group);
  const d = escapeRegExp(decimal);
  const m = new RegExp(`^(\\d{1,3}(?:${g}\\d{3})+|\\d*)(?:${d}(\\d+))?$`).exec(s);
  if (!m || (m[1] === "" && m[2] === undefined)) return null;
  const int =
    m[1]
      .split(group)
      .join("")
      .replace(/^0+(?=\d)/, "") || "0";
  const sign = negative ? "-" : "";
  return m[2] === undefined ? sign + int : `${sign}${int}.${m[2]}`;
}

// hasMalformedGrouping reports text that uses the locale's grouping mark but not
// as a thousands separator (#933): "1,5", "12,34,567", "1234,567" in en-GB;
// "1.5" in id-ID. A group mark must be followed by exactly three digits, and the
// strict reader above refuses the rest rather than guess whether it meant a
// decimal. Text that has no grouping mark between digits, or that reads fine, is
// not malformed grouping (it may still be unreadable for another reason).
export function hasMalformedGrouping(text: string, locale?: Locale): boolean {
  const { group } = numberSeparators(locale);
  const between = new RegExp(`\\d${escapeRegExp(group)}\\d`);
  return between.test(text) && parseLocaleNumber(text, locale, { allowNegative: true }) === null;
}

// Entry limits (ADR-0011 precision shapes, ADR-0060 R1 ranges). The backend owns
// the range per column (internal/scaled) and answers a value past it 422
// VALUE_OUT_OF_RANGE; these stop the input before it gets there. Money and a
// price per unit are 4 decimals and 12 integer digits; quantities, position and
// FX rates are 8 decimals and 10 integer digits; the inflation rates (monthly
// and the assumed annual one) are 4 decimals and 5; gold purity is a 0-1
// fraction; a term in months is a whole number. A price per unit takes all four
// places because a fund's NAV is quoted to four.
export const MONEY_INTEGER_DIGITS = 12;
export const QUANTITY_DECIMALS = 8;
export const QUANTITY_INTEGER_DIGITS = 10;
export const PRICE_DECIMALS = 4;
export const RATE_DECIMALS = 8;
export const RATE_INTEGER_DIGITS = 10;
export const INFLATION_DECIMALS = 4;
export const INFLATION_INTEGER_DIGITS = 5;
export const PURITY_DECIMALS = 4;
export const TERM_MONTHS_DIGITS = 4;
