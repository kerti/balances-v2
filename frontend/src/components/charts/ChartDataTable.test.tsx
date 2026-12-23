import { describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import { renderWithProviders } from "@/test/renderWithProviders";
import SnapshotChartImpl from "@/components/charts/SnapshotChartImpl";
import CategoryStackChartImpl from "@/components/charts/CategoryStackChartImpl";
import InvestmentPieChartImpl from "@/components/charts/InvestmentPieChartImpl";

function tableRows() {
  const table = screen.getByRole("table", { name: "Chart data" });
  return within(table)
    .getAllByRole("row")
    .map((r) => [...r.querySelectorAll("th, td")].map((c) => c.textContent));
}

// covers: INV-PRESENTATION-39
describe("chart data-table fallback", () => {
  it("SnapshotChart lists every month, carrying gap months forward, with cost", () => {
    renderWithProviders(
      <SnapshotChartImpl
        interaction={{ window: { start: 2, end: 2 }, showBrush: false, onWindowChange: () => {} }}
        snapshots={[
          { year_month: "2024-01", amount: "100" },
          { year_month: "2024-03", amount: "150" },
        ]}
        costSeries={[
          { year_month: "2024-01", cost: 90 },
          { year_month: "2024-03", cost: 90 },
        ]}
        currency="IDR"
      />,
    );
    const rows = tableRows();
    expect(rows[0]).toEqual(["Month", "Value", "Cost"]);
    // Zoomed to one month, the table still holds all three.
    expect(rows).toHaveLength(4);
    expect(rows[2][1]).toBe(rows[1][1]);
    expect(rows[3][1]).toMatch(/150/);
  });

  it("CategoryStackChart lists amounts per present category", () => {
    renderWithProviders(
      <CategoryStackChartImpl
        series={[
          {
            year_month: "2024-01-01",
            byCategory: { stock: 10, mutualFund: 0, bond: 30, timeDeposit: 0, gold: 0 },
          },
        ]}
        currency="IDR"
        window={{ start: 0, end: 0 }}
        showBrush={false}
        onWindowChange={() => {}}
      />,
    );
    const rows = tableRows();
    expect(rows[0]).toHaveLength(3);
    expect(rows[1][1]).toMatch(/10/);
    expect(rows[1][2]).toMatch(/30/);
  });

  it("InvestmentPieChart lists each non-empty slice with its share", () => {
    renderWithProviders(
      <InvestmentPieChartImpl
        slices={[
          { key: "a", label: "Alpha", value: 25, color: "red" },
          { key: "b", label: "Beta", value: 75, color: "blue" },
          { key: "c", label: "Empty", value: 0, color: "green" },
        ]}
        currency="IDR"
      />,
    );
    const rows = tableRows();
    expect(rows[0]).toEqual(["Name", "Amount", "Share"]);
    expect(rows).toHaveLength(3);
    expect(rows[1][0]).toBe("Alpha");
    expect(rows[2][2]).toMatch(/75/);
  });
});
