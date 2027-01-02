import { useTranslation } from "react-i18next";

type Props = {
  // Column headers; the first names the row label (month, slice name).
  columns: string[];
  // One entry per row, already formatted for reading aloud: rows[i][0] is the
  // row header, the rest are the cells.
  rows: { key: string; cells: string[] }[];
};

// The non-visual twin of a chart (#375): a visually hidden table carrying the
// same figures the SVG draws, so a screen-reader user can read the values a
// sighted user reads from the tooltip. It always lists every row, whatever the
// zoom window, since the window is a visual affordance.
//
// `sr-only` goes on a wrapper: a table ignores `width: 1px`, so on the table
// itself it stays full width and makes the page scroll sideways (#1122).
export function ChartDataTable({ columns, rows }: Props) {
  const { t } = useTranslation("common");
  return (
    <div className="sr-only">
      <table data-testid="chart-data-table">
        <caption>{t("chartTable.caption")}</caption>
        <thead>
          <tr>
            {columns.map((c) => (
              <th key={c} scope="col">
                {c}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r.key}>
              <th scope="row">{r.cells[0]}</th>
              {r.cells.slice(1).map((c, i) => (
                <td key={columns[i + 1] ?? i}>{c}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
