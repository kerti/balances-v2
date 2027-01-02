import { test, expect, type Page } from "@playwright/test";

// Dashboard amounts at ten digits and up (#1122). `formatCurrency` puts a
// non-breaking space between symbol and number, so an amount is one unbreakable
// string: it can only fit or spill, and the card's `overflow-hidden` clips a
// spill without any page scroll. So this measures the drawn text itself against
// its card's content box, not just `scrollWidth`.
//
// The reports are stubbed in the browser: the sizes, the sign and both locales
// are the fixture, and no shared-household data is written.

const WIDTHS = [360, 390];
const LOCALES = ["en-GB", "id-ID"];
// Net worth in IDR: 10, 11 and 12 digits, and a negative one.
const NET_WORTHS = [8_888_888_888, 88_888_888_888, 888_888_888_888, -888_888_888_888];

function monthsAgo(n: number) {
  const d = new Date();
  d.setDate(1);
  d.setMonth(d.getMonth() - n);
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}`;
}

function report(ym: string, nw: number, memberId: string) {
  const size = Math.abs(nw);
  const money = (n: number) => n.toFixed(2);
  return {
    year_month: `${ym}-01T00:00:00Z`,
    generated_at: null,
    reporting_currency: "IDR",
    nw_total: money(nw),
    nw_assets: money(size),
    nw_investments: money(size),
    nw_receivables: money(size),
    nw_liabilities: money(3 * size - nw),
    earned_income_total: money(size),
    investment_return_total: money(-size),
    asset_value_change: money(size),
    write_offs: "0",
    tracking_changes: "0",
    derived_living_expenses: money(size),
    user_breakdowns: { joint: { nw: money(nw) }, [memberId]: { nw: money(nw) } },
    stale_positions: [],
    write_off_positions: [],
    tracking_change_positions: [],
    unsettled_terminations: [],
    fx_rates_used: {},
    missing_fx: [],
  };
}

// Every figure drawn in a card must sit inside that card's content box.
async function spills(page: Page) {
  return page.evaluate(() => {
    const out: string[] = [];
    for (const content of document.querySelectorAll('[data-slot="card-content"]')) {
      const style = getComputedStyle(content);
      const box = content.getBoundingClientRect();
      const left = box.left + parseFloat(style.paddingLeft);
      const right = box.right - parseFloat(style.paddingRight);
      const walker = document.createTreeWalker(content, NodeFilter.SHOW_TEXT);
      while (walker.nextNode()) {
        const node = walker.currentNode;
        const parent = node.parentElement;
        if (!/\d/.test(node.textContent ?? "") || !parent || parent.closest(".sr-only, option"))
          continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        const r = range.getBoundingClientRect();
        if (r.width === 0) continue;
        if (r.left < left - 1 || r.right > right + 1) {
          const by = Math.round(Math.max(left - r.left, r.right - right));
          out.push(`"${node.textContent}" spills by ${by}px`);
        }
      }
    }
    return out;
  });
}

// covers: INV-PRESENTATION-08
test(
  "ten- to twelve-digit dashboard amounts stay inside their cards on a phone",
  { tag: "@smoke" },
  async ({ page }) => {
    test.setTimeout(120_000);
    let locale = LOCALES[0];
    let netWorth = NET_WORTHS[0];

    const me = await (await page.request.get("/api/me")).json();
    await page.route(/\/api\/me$/, (route) =>
      route.fulfill({ json: { ...me, locale, multi_currency_enabled: true } }),
    );
    await page.route(/\/api\/fx-rates(\?.*)?$/, (route) =>
      route.fulfill({
        json: [
          {
            id: "00000000-0000-4000-8000-000000000001",
            currency: "USD",
            year_month: `${monthsAgo(1)}-01T00:00:00Z`,
            rate: "1",
          },
        ],
      }),
    );
    await page.route(/\/api\/reports(\?.*)?$/, (route) =>
      route.fulfill({
        json: [
          report(monthsAgo(12), -netWorth, me.id),
          report(monthsAgo(1), -netWorth, me.id),
          report(monthsAgo(0), netWorth, me.id),
        ],
      }),
    );
    await page.addInitScript(() =>
      localStorage.setItem("balances.dashboard.secondaryCurrency", "USD"),
    );

    for (const width of WIDTHS) {
      await page.setViewportSize({ width, height: 844 });
      for (locale of LOCALES) {
        for (netWorth of NET_WORTHS) {
          const at = `${netWorth} ${locale} @${width}px`;
          await page.goto("/");
          await expect(page.getByTestId("dashboard-headline")).toContainText("888");
          await expect(page.getByTestId("dashboard-secondary-amount")).toContainText("888");
          await expect(page.locator(".recharts-yAxis-tick-labels").first()).toBeVisible();
          await page.evaluate(() => document.fonts.ready);
          const chart = page.locator(".recharts-surface").first();
          await chart.scrollIntoViewIfNeeded();
          const box = (await chart.boundingBox())!;
          await page.mouse.move(box.x + box.width / 2, box.y + 80);
          await page.mouse.move(box.x + box.width / 2 + 5, box.y + 82);
          await expect(page.locator(".recharts-tooltip-wrapper")).toContainText("888");

          expect.soft(await spills(page), `text outside its card, ${at}`).toEqual([]);
          const scroll = await page.evaluate(
            () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
          );
          expect.soft(scroll, `horizontal page scroll, ${at}`).toBeLessThanOrEqual(1);
        }
      }
    }
  },
);
