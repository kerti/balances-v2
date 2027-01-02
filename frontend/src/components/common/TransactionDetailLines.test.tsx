// A maturity's principal and interest each get their own line, in the desktop
// table row and on the phone card (#1123).
import { afterEach, describe, expect, it } from "vitest";
import { screen } from "@testing-library/react";
import i18n from "@/i18n";
import { TransactionCard } from "@/components/common/TransactionCard";
import { TransactionRow } from "@/components/common/TransactionRow";
import { renderWithProviders } from "@/test/renderWithProviders";
import type { InvestmentTransaction } from "@/api/types";

const maturity: InvestmentTransaction = {
  id: "t1",
  investment_id: "i1",
  transaction_type: "maturity",
  transaction_date: "2026-06-15T00:00:00Z",
  currency: "IDR",
  description: null,
  amount: null,
  quantity: null,
  price_per_unit: null,
  principal_amount: "10000000",
  interest_amount: "300000",
  principal_disposition: "rolled_to_new",
  interest_disposition: "cash_out",
  created_by: "u1",
  created_at: "2026-06-15T00:00:00Z",
  updated_by: "u1",
  updated_at: "2026-06-15T00:00:00Z",
};

// Neither renderer fires a mutation here; only the shape is needed.
const mutation = { mutate: () => {}, isPending: false } as never;

function renderRow(transaction: InvestmentTransaction) {
  renderWithProviders(
    <table>
      <tbody>
        <TransactionRow
          transaction={transaction}
          quantityUnit="sh"
          updateMutation={mutation}
          deleteMutation={mutation}
        />
      </tbody>
    </table>,
  );
}

const lines = () => screen.queryAllByTestId("transaction-detail").map((el) => el.textContent);

describe("transaction detail lines", () => {
  afterEach(async () => {
    await i18n.changeLanguage("en-GB");
  });

  it.each([
    ["en-GB", /^P .*10,000,000\.00 \(rolled\)$/, /^I .*300,000\.00 \(cash\)$/],
    ["id-ID", /^P .*10\.000\.000,00 \(gulung\)$/, /^B .*300\.000,00 \(kas\)$/],
  ])("splits a desktop maturity over two lines (%s)", async (locale, principal, interest) => {
    await i18n.changeLanguage(locale);
    renderRow(maturity);
    expect(lines()).toEqual([expect.stringMatching(principal), expect.stringMatching(interest)]);
  });

  it("shows one line when a maturity has only principal", () => {
    renderRow({ ...maturity, interest_amount: null });
    expect(lines()).toEqual([expect.stringMatching(/^P /)]);
  });

  it("keeps a buy on one line", () => {
    const trade = { ...maturity, principal_amount: null, interest_amount: null, amount: "6600" };
    renderRow({ ...trade, transaction_type: "buy", quantity: "60", price_per_unit: "110" });
    expect(lines()).toEqual([expect.stringMatching(/^60 sh @ .*110\.00$/)]);
  });

  it("shows no detail line for a coupon", () => {
    renderRow({
      ...maturity,
      transaction_type: "coupon",
      principal_amount: null,
      interest_amount: null,
      amount: "6600",
    });
    expect(lines()).toEqual([]);
  });

  it("splits a maturity over two lines on the phone card", () => {
    renderWithProviders(
      <TransactionCard
        transaction={maturity}
        quantityUnit="sh"
        updateMutation={mutation}
        deleteMutation={mutation}
      />,
    );
    expect(lines()).toEqual([
      expect.stringMatching(/^P .*\(rolled\)$/),
      expect.stringMatching(/^I .*\(cash\)$/),
    ]);
  });
});
