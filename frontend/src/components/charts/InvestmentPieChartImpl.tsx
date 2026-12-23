import { useTranslation } from "react-i18next";
import { Cell, Pie, PieChart } from "recharts";
import { ChartDataTable } from "@/components/charts/ChartDataTable";
import {
  ChartContainer,
  ChartLegend,
  ChartLegendContent,
  ChartTooltip,
  ChartTooltipContent,
  type ChartConfig,
} from "@/components/ui/chart";
import { formatCurrency, formatPercent } from "@/lib/format";
import type { PieSlice } from "./InvestmentPieChart";

type Props = {
  slices: PieSlice[];
  currency: string;
  legendPosition?: "bottom" | "right" | "none";
  // Ordinal slices (risk low→high): keep the legend in slice order instead of
  // Recharts' default alphabetical sort.
  ordered?: boolean;
};

export default function InvestmentPieChartImpl({
  slices,
  currency,
  legendPosition = "bottom",
  ordered = false,
}: Props) {
  const { t } = useTranslation("common");
  // Drop empty slices so the pie's `nameKey`-driven legend stays tight.
  const present = slices.filter((s) => s.value > 0);
  const total = present.reduce((s, sl) => s + sl.value, 0);

  const chartConfig: ChartConfig = Object.fromEntries(
    present.map((s) => [s.key, { label: s.label, color: s.color }]),
  );

  // Recharts' `Pie` reads `dataKey` for the wedge magnitude and
  // `nameKey` for the legend identity; we shape rows accordingly.
  const data = present.map((s) => ({
    key: s.key,
    label: s.label,
    value: s.value,
    fill: s.color,
  }));

  const isRight = legendPosition === "right";
  const isNone = legendPosition === "none";

  // Container height is kept close to the donut so there's little dead vertical
  // space: `h-64` around the 220px right-legend donut (the legend sits beside
  // it, vertically centered) and the 176px bottom-legend donut; `h-52` when the
  // legend is dropped entirely (Tags mobile — the cards below double as it).
  const containerHeight = isRight
    ? "h-64 w-full max-w-sm mx-auto"
    : isNone
      ? "h-52 w-full"
      : "h-64 w-full";

  const tableColumns = [t("chartTable.name"), t("chartTable.amount"), t("chartTable.share")];
  const tableRows = present.map((s) => ({
    key: s.key,
    cells: [
      s.label,
      formatCurrency(String(s.value), currency),
      formatPercent(total > 0 ? (s.value / total) * 100 : 0, undefined, 1),
    ],
  }));

  return (
    <div>
      <ChartContainer config={chartConfig} className={containerHeight}>
        <PieChart margin={isNone ? { top: 0, right: 0, bottom: 0, left: 0 } : undefined}>
          <ChartTooltip
            content={
              <ChartTooltipContent
                nameKey="key"
                hideLabel
                formatter={(value, _name, item) => {
                  const pct = total > 0 ? (Number(value) / total) * 100 : 0;
                  const amount = formatCurrency(String(value), currency);
                  const label = item.payload.label as string;
                  return `${label}: ${amount} (${formatPercent(pct, undefined, 1)})`;
                }}
              />
            }
          />
          <Pie
            data={data}
            dataKey="value"
            nameKey="key"
            innerRadius={isRight ? 60 : 48}
            outerRadius={isRight ? 110 : 88}
            paddingAngle={1}
            isAnimationActive={false}
          >
            {data.map((d) => (
              <Cell key={d.key} fill={d.fill} stroke="var(--background)" />
            ))}
          </Pie>
          {isNone ? null : isRight ? (
            <ChartLegend
              layout="vertical"
              verticalAlign="middle"
              align="right"
              itemSorter={ordered ? null : undefined}
              content={<ChartLegendContent nameKey="key" className="flex-col items-start" />}
            />
          ) : (
            <ChartLegend
              itemSorter={ordered ? null : undefined}
              content={<ChartLegendContent nameKey="key" />}
            />
          )}
        </PieChart>
      </ChartContainer>
      <ChartDataTable columns={tableColumns} rows={tableRows} />
    </div>
  );
}
