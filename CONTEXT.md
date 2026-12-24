# Balances v2

A personal-finance app that tracks **net worth** via end-of-month balance snapshots across all of a
Household's positions. Investment instruments additionally keep a transaction ledger for cost-basis
and income reporting; snapshot tables remain the source of truth for net worth.
Transaction-by-transaction cash-flow tracking (Mint / YNAB style) is a deliberate non-feature.

**Canonical casing:** the product name is **"Balances"** (capital B) — logo wordmark, app title, value-prop
copy, email headers. The common noun **"balances"** stays lowercase (account balances, month-end
balances, "enter your balances"). They disambiguate in the same sentence: *"Each month you enter your
balances; Balances tracks your net worth."*

## Language

### Top-level groups

**Position**: One tracked thing in any of the four groups — a bank account, a property, a loan, a
stock, a receivable. The domain, code and docs word only: the UI never shows it. Copy names the
subtype ("bank account", "bond") and falls back to **item** where it must stay generic.

**Asset**: A position with positive value that is not an investment instrument — bank account,
property, vehicle. _Avoid_: holding, account (reserved for the auth user identity).

**Liability**: A debt owed by the Household. Either **personal** (informal — owed to family,
friends) or **institutional** (formal — mortgage, bank loan, outstanding credit-card balance).

**Receivable**: Money owed *to* the Household by another party.

**Investment**: A position in a tradable or fixed-income instrument. Subtypes below. Every Investment
also carries a **Risk profile** — `low | medium | high`, a `NOT NULL` forced choice on create (no
default, so the Household commits deliberately; mutable after). It is the Household's own read of the
position's risk, orthogonal to `subtype`, and is a first-class reporting dimension (the investment
risk pie, and the investment-performance breakdown on the PDF report). Contrast the free-form,
optional, at-most-one **Tag** (a *chosen* grouping, default Untagged) — a Risk profile is mandatory,
closed-enum, and every Investment has exactly one.

### Investment subtypes

**Stock**: A position in an individual equity, tracked per ticker.

**MutualFund**: A position in a single mutual fund, tracked per fund.

**Bond**: A fixed-income instrument with face value, coupon rate, and maturity. Each Bond is either
**GovtPrimary** (issued directly by government, typically held to maturity) or **SecondaryMarket**
(purchased on the secondary market, may trade before maturity). Coupon frequency is one of `monthly
| quarterly | semi_annual | annual` — Indonesian retail (ORI/SBR/SR/ST) pays monthly; tradeable govt
FR series and most corporates pay semi-annually. For floating-rate instruments (SBR, ST) the stored
coupon rate is the *current* rate; the user edits it on each reset. **Coupon disposition** is a stored
per-bond enum (`bond_details.coupon_disposition`, `pays_out | accrues`, default `pays_out`, #66):
`pays_out` — Indonesian govt-primary retail coupons pay out *directly to the user's bank account* each
period (tracked as a Coupon Transaction; the bond's accrued component at any snapshot is structurally
0); `accrues` — secondary-market and corporate bonds typically *accrue* between coupon dates (accrued
> 0 between coupons, resets at each coupon). It drives the accrued-interest snapshot form's default
(0 vs a forced entry) and copy. The Snapshot model accommodates both: accrued is a breakdown column,
0 is valid. A bond's **term** is the window `[earliest live Buy, maturity_date]` — derived from the ledger, never stored, so a bond with no Buy yet (a secondary-market purchase not recorded) has only the maturity end; maturity must fall strictly after the earliest Buy, and every Snapshot (month) and Transaction (day) must stay inside it, so editing the maturity or moving/deleting the earliest Buy is refused when it would strand history (INV-BONDS-05, #574). _Avoid_: Obligation, Obligasi.

**Gold**: A position in physical or paper gold, tracked by quantity (typically grams).

**TimeDeposit**: A locked principal at a bank with a fixed interest rate and maturity date.
*Indonesian: deposito.* _Avoid_: Deposit (ambiguous with cash held in a bank account). Its
**term** is the window `[placement_date, maturity_date]` (maturity strictly after placement); every
Snapshot (at month granularity) and the terminal Maturity Transaction must fall inside it — enforced
in the repo layer, with the maturity-after-placement half backed by a DB CHECK
(`time_deposit_details_maturity_after_placement`).

### Snapshots and transactions

**Snapshot**: A monthly observation of a position's value. Asset / Liability / Receivable snapshots
record an amount in a currency. Stock / MutualFund / Gold snapshots record quantity, market price
per unit, and total value (= quantity × price). Bond / TimeDeposit snapshots record total value and
accrued interest, where **total value is dirty** — it already includes the accrued interest.
`accrued_interest` is carried as a breakdown column for income-tracking visibility, not as an
additive component. Net-worth aggregation sums `total value` uniformly across all snapshot tables.
All snapshot values are entered manually from statements; the system does not auto-compute interest
or market value. A Snapshot belongs to exactly one month: its `year_month` is immutable after
creation. **Moving** a reading to another month is one atomic act that archives (soft-deletes) the
original and records a new Snapshot in the target month; a close Snapshot can't be moved.
**Replacing** a month's value from any flow (editing it, bulk entry, import, Record snapshot) works the same way:
the earlier Snapshot is archived, never overwritten. A
single-item replace or delete can be undone from its confirmation toast; a bulk save cannot, but
its displaced values are still archived. Its
optional `as_of_date` (the statement date) must fall **within that same calendar month**, which a DB
CHECK on every snapshot table and bounded date inputs in the UI enforce. The statement date is only
ever what the user entered: it is never filled in for them.

A month has at most one Snapshot per Position. Recording a value for a month that already has one
**replaces** it, and the UI says so before you save; that is the rule for the single dialog, bulk
entry and import alike. Recording a value that didn't change is still a Snapshot (an observation):
it ends the Position's **stale** listing for that month, and carry-forward does not. Re-recording a
month with every field identical to its live Snapshot is **unchanged**, not a replace: nothing is
written or archived.

A write on one Position never writes another Position's Snapshot. Where value moves between
Positions — a closed account's balance landing in another, a trade's cash leaving a bank account —
the receiving Position's own Snapshot records it, entered by the Household.

**Transaction**: An event in an Investment instrument's ledger. Types: **Buy**, **Sell**,
**Coupon**, **Dividend**, **Distribution**, **Fee**, **Maturity**.

- **Buy / Sell** — a trade; quantity changes hands, with a price per unit and a cash impact.
- **Coupon / Dividend / Distribution** — periodic income payments. The cash impact is *not*
  propagated to any bank-account snapshot; the user reads the resulting cash off their bank
  statement at the next month-end.
- **Fee** — a manager-imposed charge against the instrument. Records `fee_cash_amount`, `currency`,
  optional `fee_quantity_deducted` (for unit-settled instruments, e.g. gold or some mutual-fund
  classes), and optional `price_per_unit` for the conversion. NAV-embedded fees (typical for mutual
  funds) are not recorded — already reflected in the price snapshot.
- **Maturity** — an instrument's terminal event (Bond redemption, TimeDeposit completion). Carries
  `principal_amount`, `interest_amount`, and a disposition for each (`rolled_to_new` or `cash_out`),
  expressing whether the piece was reinvested or paid out. TimeDeposit auto-rollover bank policies:
  principal + interest both rolled (`auto_renew_with_interest`), principal rolled with interest paid
  out (`auto_renew_principal`), or both paid out (`no_rollover`). `cash_out` portions do not
  auto-update bank balances (ADR-0003) — they appear in the next bank statement. When principal or
  interest is rolled, a fresh TimeDeposit Position is created with its `principal` set to the
  rolled-over amount.

### Position lifecycle

Every Position carries a **status** (default `active`) and an optional `terminated_at` date marking
when it left the Household's portfolio, plus an optional free-text `termination_note`. Status values
vary per group:

- **Asset**: `active`, `closed` (bank account), `sold` (vehicle, property), `disposed`, `untracked`
- **Liability**: `active`, `paid_off`, `forgiven`, `written_off`, `untracked`
- **Receivable**: `active`, `collected`, `written_off`, `untracked`
- **Investment**: `active`, `sold` (fully exited), `matured` (Bond, TimeDeposit), `untracked`

`untracked` is the one terminal status that asserts nothing about where the value went — the Position
left the Household's books because the books' coverage changed, not because it was settled, disposed
or lost ([[adr-0053]]). It is the only terminal status available to every group, including Investment,
which takes no write-off status ([[adr-0052]] §5) because a genuine total loss is truthfully a negative
Investment Return — a departing member's portfolio is not.

Every Position also carries an **entry type** (default `acquired`) recording how it entered the books:
`acquired` — funded from wealth the Household was already tracking — or `newly_tracked`, the entry-side
mirror of `untracked`. The Household declares it when creating the Position and can correct it
afterwards; the report regenerates.

A non-active Position contributes to net worth only for months ending on or before `terminated_at`.
Its historical Snapshots and Transactions remain intact and queryable; only its forward contribution
is suppressed. Snapshot carry-forward does not extend a Position past its `terminated_at`.

**Terminating a Position writes a 0-value close Snapshot at its termination month**, in every group
([[adr-0052]]) — a Position that left the portfolio during month `M` holds nothing at month-end. Any
Snapshot the Household had already recorded for that month is archived (soft-deleted) rather than
overwritten, so un-terminating restores it. This is what keeps both legs of a settlement in the same
month: the cash moves in `M` and the Position empties in `M`, so net worth nets out and the Living
Expenses residual is untouched. The **termination-month change is never a mark change** — it is
either settled by cash, or it is a Write-Off, or it is a Tracking Change.

Reactivation (a closed bank account reopened, a sold property bought back) creates a new Position
row rather than flipping `terminated_at` back to NULL — keeping termination periods unambiguous.
This applies uniformly, including to TimeDeposit auto-rollovers: each rollover creates a fresh
TimeDeposit Position with a new `placement_date`.

### Tags

**Tag**: A household-defined label attached to a Position to group it on a breakdown report. Each
Position carries **at most one** Tag (default none → an **Untagged** bucket). A Tag is free-form —
the Household names it and picks its colour from a fixed swatch palette — and carries no built-in
financial meaning: "by bank", "by goal", "by risk bucket" are all Tag values the Household chooses,
not a fixed taxonomy. Tags are orthogonal to every domain field (a Tag is *not* the bank-account
`bank_name`) and assert nothing about where a Position's value is held. **Income is not taggable** —
it is a flow event, not a Position. The Tag-breakdown report sums each Tag's Positions by
most-recent-snapshot value (the net-worth carry-forward rule), converted into the reporting currency
by the same engine pass as the dashboard (a Position with no rate is left out and warned), showing
Liabilities as their own negative slice plus the Untagged bucket so proportions stay honest.
_Avoid_: Group (reserved for the four top-level groups), Category (reserved for Income categories),
Label.

### Identity and ownership

**Household**: The unit of access and aggregation — the people sharing economic life and tracking
net worth together. Every Position, Snapshot, Transaction, and Income event belongs to exactly one
Household. A Household carries a `display_name` and a `reporting_currency` (the currency net-worth
aggregates are computed in). _Avoid_: Family, Team, Tenant.

**User**: An individual member of a Household. A User belongs to exactly one Household (v1;
multi-household membership is deferred). All Users in a Household have full read/write access to all
its data. Users carry a `display_name`, `email`, `locale` (UI language, default `en-GB` — the
lingua-franca fallback for an unknown visitor; an Indonesian browser is still routed to
`id-ID` by the pre-auth picker's navigator pre-fill), and `time_zone` ("current month"
interpretation, default `Asia/Jakarta`).

**Founder**: The User who bootstrapped a Household — the one who chose *Start your own household* at
the Onboarding gate (`createFounder`, [[adr-0017]], [[adr-0038]]). Founding is a **deliberate choice**,
not the absence of an invitation: pending invitations may have existed and been declined. "Founder"
denotes *creation lineage only, not a role or permission tier*: every User in a Household has equal
full read/write access (see User). Contrast: an **invited member** joins an existing Household by
accepting an email-token invitation. _Avoid_: Owner, Admin (imply a privilege the model doesn't grant).
The one carve-out ([[adr-0039]]): on a local-auth self-host, the founder/first account may **reactivate a
_dormant_ member** (a row with no credential, e.g. after a restore) by issuing a one-time set-password
secret. This is operator **bring-up**, not a standing power — it cannot touch a member who already holds
a credential, so it is not impersonation and does not breach the equal-peers model. A second carve-out
([[adr-0040]]): only the founder may trigger whole-Household **Erasure** — the one irreversible action
that ends every member's access at once, not a privilege exercised over peers individually.

**Onboarding**: The one-time resolution, on a brand-new Google identity's first sign-in, of *which
Household this person belongs to* — join an existing Household they hold a pending invitation to, or
found their own ([[adr-0038]]). The choice is made **after** Google verifies the identity (so the
verified email can surface pending invitations the person never clicked a link for) and is
**irreversible**: a User belongs to exactly one Household with no leave/switch (see User, [[adr-0017]]).
Until the choice is committed no `users` row exists — the verified identity is held in a short-lived
**onboarding handshake** (a transient, pre-account auth record, not Household data; never backed up).
_Avoid_: signup, registration (overload the irreversible household-binding it carries).

**Ownership** (Position attribute): Each Position carries an Ownership mode:

- **SoleOwner** — attributed to a specific User for net-worth-breakdown purposes (e.g., "her
  brokerage account").
- **Joint** — owned by the Household as a whole, no per-user attribution (e.g., a joint bank
  account).

Ownership reflects the Household's *intent* for attribution in reports — not the legal deed or
account-holder name. A property whose deed lists one spouse may still be tracked as Joint if the
Household considers it shared.

### Currency and net worth

**Native currency**: The currency a position is denominated in. Stored on every monetary value.

**Reporting currency**: The Household's chosen currency for net-worth aggregation (default IDR).
Non-native amounts are converted using a monthly FX rate, entered manually in v1.

**FX rate**: A per-`(Household, year_month, foreign currency)` rate giving units of reporting
currency per 1 unit of the foreign currency. By convention it is the **month-end** rate for that
`year_month` (matching the month-end Snapshot model); there is no exact as-of-date. The reporting
currency itself needs no rate (implicitly 1). For month `M`, a foreign currency converts at its most
recent rate with `year_month ≤ M` (carry-forward, mirroring Snapshots). A foreign currency held in
`M` with **no** rate at or before `M` cannot be converted: those Positions are excluded from the
converted totals and surfaced as a **missing-FX** warning (distinct from stale positions) rather
than silently treated as 1:1. An external feed (Frankfurter/ECB) is a deferred swap-in (ADR-0002).

**Multi-currency reporting** (Household setting): A toggle (`multi_currency_enabled`, default
**off**). When **off**, currency is pinned to the reporting currency everywhere — no currency picker
on monetary inputs, no FX-rate entry, no missing-FX path — and net worth sums native amounts
directly. When **on**, currency pickers, FX-rate entry, and conversion activate. The toggle gates UI
exposure and whether conversion runs; it does **not** change storage — every monetary value still
carries its `currency` (ADR-0002). Entering a foreign-currency Position requires the toggle on;
turning it off again is blocked while foreign-currency Positions exist.

**Net Worth**: For a given Household and month, `Σ(Asset, Receivable, Investment snapshots) −
Σ(Liability snapshots)`, all converted to the reporting currency. Reported per-Household (the total)
or broken down by User via each Position's Ownership — SoleOwner Positions contribute fully to their
User's column; Joint Positions go in a dedicated **Joint** column rather than split across members
(a split would imply a per-member division the Household hasn't asserted). The total is the sum of
every User column plus the Joint column.

For month `M`, each Position contributes its **most recent Snapshot with `year_month ≤ M`** (provided
the Position is active, or terminated after `M`). This single rule covers the in-progress month,
mid-history gaps, and never-yet-snapshotted Positions uniformly: no Snapshot at or before `M` → the
Position contributes nothing to `M`. Carry-forward is **unbounded** — a Position with no newer
Snapshot keeps contributing its last known value until a newer Snapshot or its `terminated_at`.
Whenever a Position's contributing Snapshot predates `M` (`year_month < M`), the Position is listed
in that month's **stale positions** as a data-entry nudge — not an error, does not suppress the
contribution.

### Income and cashflow

**Income**: A flow event recording earned cash entering the Household from outside — salary,
business income, rental income, gifts, refunds, payouts. Distinct from Investment cash events
(Coupon / Dividend / Distribution / Maturity), which are returns from positions already held.

Each Income event has: `date`, `amount`, `currency`, `category` (closed enum), `description` (free
text, optional), and `ownership` (`SoleOwner` or `Joint`). Categories: **Salary**,
**BusinessIncome**, **RentalIncome**, **Pension**, **Interest**, **Gift**, **TaxRefund**,
**InsurancePayout**, **Other**. `Interest` is bank/deposit interest received as cash (distinct from
Investment Return). `description` provides sub-categorisation within a category — e.g., base monthly pay and
travel per-diem are both `Salary`, distinguished by description in drill-downs but rolled up at the
category level for top-line reporting.

**Regularity**: A stored per-event flag on Income — **Regular** (can be counted on: pay, pension,
rent) or **One-off** (bonus, severance, gift). Chosen by the Household per event, independent of
category. Stored as `routine | incidental`; the UI says Regular / One-off (Bahasa: Rutin / Sekali
waktu). _Avoid_: Routine, Incidental (in copy).

**Active vs Passive income**: A **category-derived** partition over Income, used by the financial
statistics ([[adr-0048]]) — it is *not* a stored per-event attribute. **Active income** (earned by
labour): `Salary` + `BusinessIncome`. **Passive income** (received without ongoing labour):
`RentalIncome` + `Pension` + `Interest`. The remaining categories (`Gift` / `TaxRefund` / `InsurancePayout` /
`Other`) are **neither** — irregular, one-off, excluded from both. Investment returns are passive in
spirit but are *not* an Income category (they live in **Investment Return**); whether they count as
"passive" depends on the metric (see **Passive income (two scopes)** below). A per-event active/passive
override is a deliberately-deferred future refinement — the category mapping is the source of truth
today.

Like Investment cash events (ADR-0003), Income events do **not** auto-update bank-account snapshots.
The cash arrives via the next bank statement; the Income event supports the income-statement view and
cashflow approximation, not net worth (which the snapshot tables already capture).

**Comprehensive income identity**: `ΔNet Worth = Earned Income + Investment Return + Asset Value
Change + Write-Offs + Tracking Changes − Living Expenses`. Earned Income is tracked explicitly. Investment Return is
derived per-instrument per-month as `ΔSnapshot_value + cash_paid_out_to_bank − cash_paid_in_from_bank`
(covering unrealised price movement, realised gains from Sells, and yield from Coupons / Dividends /
Distributions / Maturities; net of Fees). **Asset Value Change** is the non-cash mark change of
non-financial Assets — the signed sum of `ΔSnapshot` over property and vehicle Positions
(depreciation, leasehold amortization, or revaluation up); it moves net worth without any cash
changing hands. **Write-Off** is the value a Position carried into its termination month when no cash
settled it ([[adr-0052]]) — a `disposed` Asset, a `forgiven` or `written_off` Liability, a
`written_off` Receivable. One signed figure, so a forgiven debt reads positive; the Positions behind
it are listed beneath the line. An Investment needs no write-off status: a position that lost its
value is a genuine negative Investment Return, recorded as a `sold` with a 0-proceeds Sell.

**Tracking Change** is the value a Position brought into, or took out of, the Household's books when
what changed was the books' **coverage** rather than earning, spending or investing ([[adr-0053]]) — a
spouse's accounts joining at marriage, a dormant passbook finally entered years into tracking, a
departing member's Positions leaving. One signed figure like Write-Offs, positive when value enters;
the Positions behind it are listed beneath the line. It fires at the Position's **first Snapshot month**
on the way in and at its termination month on the way out, so it cancels ΔNet Worth structurally. It is
declared, never inferred: a first Snapshot alone cannot distinguish onboarding a passbook from buying a
car with tracked cash — both are a Position appearing with no prior value, and only the Household knows
which happened. Living Expenses are the residual — itemised expense tracking is a non-feature
(ADR-0001). Because Investment Return already absorbs investment mark changes (they cancel in the
residual), Asset Value Change pulls out property/vehicle marks, Write-Offs pulls out value that vanished
without cash, and Tracking Changes pull out value that crossed the books' edge, the residual is a
genuine **cash-spending** proxy, not a catch-all conflating non-cash depreciation with spending.

### Financial statistics

**Financial statistics**: A household-health scorecard on the monthly report ([[adr-0048]]) — four
ratios that turn the raw net-worth figures into "how are we doing" signals for a non-technical
audience. Every flow input (income, living expenses, passive income, investment return) is smoothed
as a **trailing-12-month average** (or fewer months when the history is shorter) so a single
lumpy month does not dominate. Rendered as a placeholder slot until built (ADR-0045 reserved it).

**Instant Liquidity**: **Cash / cash-equivalent accessible now** — in this domain, `bank_account`
Assets only (nothing else settles same-day). The depletable-buffer and liquidity metrics build on
this pool.

**Inflation rate**: A per-`(Household, year_month)` figure modelling the same way as an **FX rate** —
household-scoped, month-stamped, manually entered from a reputable source (v1), no currency
dimension (one series per Household). Each entry is an **annualized (YoY) percentage** (the headline
figure sources publish), and may be **negative** in a deflation month. It feeds only the Fund
Resilience projection. Before any month is entered, an **assumed annual inflation** Household setting
(annual %, default 3.5) stands in; stored monthly figures, once present, override it via the
trailing-12 average (converted annual→monthly in the projection).

**Passive income (two scopes)**: The word "passive income" resolves to *different sets* depending on
the metric, and both are named to keep them apart:
- **Passive cash income** = `RentalIncome` + `Pension` + `Interest` + **paid-out bond coupons**
  (`coupon_disposition='pays_out'`, materialized as `passive_coupon_cash`, #476). Real cash that keeps
  arriving after active income stops — used as the draw-offset in Fund Resilience. `Interest` is
  external bank cash; a paid-out coupon is realized cash that left the pool for the bank — both belong
  here cleanly. Excludes Investment Return *own growth* (which the projection already models as the
  pool's own growth, so counting it here would double-count). The coupon slice is the one subtlety:
  the domain keeps coupon yield inside Investment Return, so the paid-out coupon is **added to passive
  cash and removed from own-return `g`** at render time — the numerator is unchanged, but the Fund
  Resilience `g`/draw-offset partition moves (it stops compounding and becomes a fixed draw-offset).
  **Accruing** coupons record no Coupon Transaction; their yield lands as snapshot growth and stays in
  `g`, mark-to-market — never counted as passive cash.
- **Total passive income** = passive cash income + **Investment Return own growth** (= Investment
  Return less the paid-out coupon already in passive cash). The Passive-Income Ratio numerator; the
  coupon split leaves it unchanged (passive cash gains the coupon, own growth loses it). Because it
  includes Investment Return (unrealised marks included), it **swings with the market and can go
  negative** in a bad year — a deliberate, labelled property.

**The four ratios**:
- **Cash-Flow Ratio** (savings rate) = `(Income − Living Expenses) / Income`, a percentage. Share of
  earned income kept rather than spent.
- **Passive-Income Ratio** = `Total passive income / Living Expenses`, a percentage. `≥ 100%` means
  passive income alone covers the household's spending — financial independence.
- **Instant-Liquidity Ratio** = `Instant Liquidity / total Investment value`, a percentage. A **cap**
  gauge, not a floor: *above* the household's target (default intent ~5%) signals idle cash that
  should be moved into investments.
- **Fund Resilience**: a month-by-month **depletion projection** answering "if all active income
  stopped next month, how many months until the investments are exhausted, given current lifestyle?"
  Starting from total Investment value, each month the pool grows by the (derived, trailing-12)
  investment-return rate and is drawn down by living expenses net of continuing passive cash income;
  expenses and passive income both inflate by the inflation rate each month. Reported in **months**,
  or **"indefinite"** when the pool never depletes (the household has effectively reached financial
  independence). The living-expenses figure is the derived residual, and the statistic says so.

**Investment performance**: A separate PDF-report block ([[adr-0048]] amendment) reading investment
**return as a rate** rather than a rupiah figure — return over the capital it was earned on. A
bucket's rate = its return ÷ its **opening** (prior-month) invested value; opening (not average or
closing) capital, "return on what you started the month holding". Shown three ways — **total**, by
**Risk profile** (`low/medium/high`), by **instrument type** (`subtype`) — each paired with its
**trailing-12-month** figure. Both partitions are complete (both attributes are `NOT NULL` on every
Investment), so the *amounts* reconcile to the total; the *rates* do not sum (each divides by its own
base) — deliberate. The trailing-12 rate is the **geometric compound** `Π(1 + rₘ) − 1` of in-window
monthly rates, not their arithmetic mean (which overstates a compounding series). A bucket with a
zero/absent opening base (first month held, or fully exited) has an **undefined** rate, rendered "—".
This is a *money-weighted opening-base approximation*, not a textbook IRR/time-weighted return — the
month-granularity snapshot model carries no intra-month dated cash flows, and the domain says so.

**Investment placement**: The month's **net new money into investments** — `(Buys + fresh TimeDeposit
placements) − (Sells + cash_out maturity principal/interest)` — shown in the same block as a share of
the opening pool, so `pool growth ≈ investment-return % + placement %`. It **excludes** TD rollover
funding / rolled-to-new maturities (recycled principal that never touches the bank — off both legs, so
an auto-renewing TD nets to 0), cash fees, and coupons/dividends (income yield, not principal, so they
don't net). It is **net, not gross**: reinvesting a matured bond nets to ~0 (the same capital cycling,
not new money), a rebalance nets to ~0, and a net-withdrawal month goes **negative** (a real drawdown
signal, not "—"). Its trailing-12 figure is an **arithmetic average** (a typical month's net flow),
*not* the geometric compound used for return — placement is a flow you average, not a compounding
growth rate.

### Backup and restore

**Backup**: A single portable artifact holding a Household's *entire* data — every Position, Snapshot,
Transaction, Income event, Tag, FX rate, Household setting, and User. It exists for **disaster
recovery** (a self-hosted device bricks or burns) and **portability** between instances (SaaS↔self-host,
either direction). It is *not* a partial-import or merge tool — bringing some data into a *live*
Household is the per-position spreadsheet import, a separate thing. A Backup is taken at one of two
fidelities the user chooses: **full fidelity** (carries soft-deleted "Recycle Bin" rows for an exact
round-trip) or **compacted** (a clean snapshot of current truth — what the user deleted is left
behind, but a snapshot a termination displaced is not "deleted" and rides along, so an undo still
works after a restore). _Avoid_: Export
(reserved for the per-position spreadsheet download), Dump.

**Restore**: Loading a Backup into a **fresh or wiped-clean** Household — never merged into a populated
one. Restore **replaces** the target Household's data wholesale. A member re-links to their restored
identity automatically by their Google `sub` (stable across instances); other members re-link on their
next sign-in — no re-invitation. Any member named in the Backup may restore (gated by an explicit
confirmation, not by Founder lineage). Restore never resurrects soft-deleted rows — resurrecting from
the Recycle Bin is a separate, unbuilt feature. _Avoid_: Import (reserved for the per-position
spreadsheet flow).

**Database copy**: A copy of the **whole instance's** database — every Household in it — taken by the
*operator* at the file or server level (for example `pg_dump`, or stopping the app and copying a
SQLite file), not through the app. It restores only into the same kind of database at a compatible
schema, only by the operator, and only as the whole instance: none of Restore's re-linking,
dormant-member or confirmation rules apply to it, because it is not a Backup. _Avoid_: Backup (reserved
for the per-Household portable artifact above), snapshot (reserved for the monthly Snapshot), Dump.

**Erasure**: Permanent, whole-Household **hard delete** — the GDPR Art. 17 right-to-erasure path
([[adr-0040]]). Founder-only, gated by typing the Household's exact name back to confirm. Reuses the
same wipe primitive Restore uses to clear a Household before loading, just with nothing loaded
after — every member's data, credentials, and sessions are gone, not soft-deleted or recoverable.
Exporting a Backup first is strongly suggested (the confirm dialog offers it) but not enforced —
there is no way to verify a file was actually saved off-device. _Avoid_: Delete (too generic — used
loosely elsewhere for soft-delete), Deactivate (implies reversible).

## Relationships

- A **Household** has 1..N **Users**; a **User** belongs to exactly one **Household**.
- Every **Asset / Liability / Receivable / Investment** belongs to exactly one **Household** and
  carries an **Ownership** mode.
- Each has zero or more **Snapshots** — typically one per month.
- An **Investment** additionally has zero or more **Transactions** — independent of its Snapshots.
- Each optionally carries **one Tag** (a household-defined grouping label); a Tag groups many
  Positions. **Income** is not taggable.
- A **TimeDeposit** auto-renewal terminates the old instrument and creates a new one; the chain is
  implicit, not modelled as a parent-child link.
- Every **Income** event belongs to exactly one **Household** and carries an **Ownership** mode;
  Income events stand alone — they don't link to any Position or Snapshot.

## Example dialogue

> **Q:** "Our house is registered in my name only — should I record it as SoleOwner?"
> **A:** Use whatever the Household *intends* for net-worth attribution. If both spouses consider the
> home shared, mark it Joint regardless of the deed. Ownership captures intent, not legal title.

> **Q:** "I get a base salary each month plus per-diem when I travel — both from the same employer."
> **A:** Two separate Income events, both category `Salary`, distinguished by description ("Base
> salary", "Per diem — Jakarta trip"). They roll up under the Salary line; descriptions surface in
> drill-downs.

> **Q:** "How do I know what I spent last month if I don't track expenses?"
> **A:** Living expenses are derived: `Earned Income + Investment Return − ΔNet Worth`. The app shows
> one residual number — itemised spending categories are not tracked.

## Flagged ambiguities

- **"Account"** meant both *bank account* (an Asset) and *user account* (auth identity). Resolved:
  "bank account" / "Asset" for the financial concept; "User" for the auth identity.
- **"Obligation"** was used for **Bond**. Resolved: Bond is canonical; Obligation / Obligasi are
  aliases to avoid in code and UI.
- **"Deposit"** was ambiguous between cash in a bank account and a fixed-term locked product.
  Resolved: TimeDeposit for the locked product; cash savings live under Asset → bank account.
- **"Holding" / "Position"** as a *shared data model* across all four groups was considered and
  rejected — the four groups are stored independently because their data shapes and lifecycles
  differ. **Position** survives as the umbrella *word* in domain prose and code, never in the UI.
- **"Description" vs "Notes"** named the same optional free text on snapshots, transactions and
  Income. Resolved: the UI says **Note** (Bahasa: Catatan); a Position's own description of itself
  stays **Description**. The stored field is `description` throughout.
- **UI vocabulary** (2026-11 audit round (d)): **Snapshot** *is* shown to users — it is the
  product's core idea, taught once in empty states, and the snapshot section is titled "Snapshots"
  everywhere. **Terminate** / **lifecycle** are not: the UI verb is **Close** ("Close {noun}",
  "Change status" once closed). Amounts are named by kind: **Balance** (bank accounts; snapshot
  tables of debts), **Owed** (liability and receivable totals and charts), **Value** (property,
  vehicles, investments, every overview total), **Amount** (only a single typed figure or a flow).
  Income regularity reads **Regular** / **One-off** (Bahasa: Rutin / Sekali waktu); the enum values
  stay `routine` / `incidental`. Interest is **Interest** everywhere. Investment copy uses plain
  terms: **Price per unit** (not NAV), **Gain / loss** (not P/L), **Where coupons go** (Paid to my
  bank / Kept in the bond), **What happened to the principal / interest** (not disposition),
  **Bought from** (The government (new issue) / Another investor (market)). UI copy never says
  "position", "terminate", "lifecycle" or "native currency": name the subtype, and fall back to
  **item** only when a sentence cannot. Currency labels follow the multi-currency setting: on, every
  amount shows its **ISO code** ("IDR", "USD"); off, the locale's own symbol ("Rp" in Bahasa).
- **"Backup"** also named the operator's file-level copy of the whole database (`pg_dump`, a copied
  SQLite file). Resolved: **Backup** is the per-Household portable artifact the app writes and reads;
  the whole-instance operator copy is a **Database copy**. Neither is a **Snapshot**.
- **"Ownership"** means the Household's *intent* for attributing a Position in breakdowns, not the
  legal deed or registered account holder.
