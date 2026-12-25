// Package backup implements whole-Household backup (export) and, in later
// slices, restore (import) — ADR-0036. A backup is a single portable artifact
// holding a Household's entire data, used for disaster recovery and
// SaaS<->self-host portability. It is a *logical* JSON export decoupled from
// the physical schema, carrying its own standalone format_version.
//
// This slice (#174) implements export only. The envelope embeds the generated
// db.* row structs directly: they already carry json tags, marshal decimals as
// strings (ADR-0011, shopspring default) and UUIDs/timestamps as strings, so
// the wire shape is full-fidelity and exact by construction.
//
// Memory note: this first implementation assembles the Household into the typed
// Envelope and encodes it in one pass. The load-bearing contract — the
// parents-before-children section order (Section field order below) — is
// honored in the output, so a future importer can stream it. Constant-memory
// per-table cursor batching is a documented refinement (ADR-0036, parking lot),
// deferred until a Household is large enough to need it; realistic alpha data
// is KB-scale.
package backup

import (
	"time"

	"github.com/kerti/balances-v2/backend/internal/db"
)

// FormatVersion is the standalone backup-format version (ADR-0036), decoupled
// from the goose migration number and the app SemVer. It bumps only when the
// backup *shape* changes.
//
// v1 → v2 (#66): bond_details gained a NOT NULL coupon_disposition column. A v1
// file has no such key on its bond entries, which would restore as NULL and trip
// the column's NOT NULL/CHECK constraint, so transforms[1] backfills 'pays_out'
// (the column's DEFAULT, reproducing pre-#66 behaviour).
//
// v2 → v3 (#412, ADR-0048): a new `inflation_rates` section (a v2 file simply
// has none — restores as empty) and a NOT NULL households.assumed_annual_inflation
// column (a v2 file has no such key, which would restore as NULL and trip the
// constraint, so transforms[2] backfills the column DEFAULT of 3.5).
//
// v3 → v4 (#594, ADR-0053): all four position tables gained a NOT NULL
// entry_type column. A v3 file has no such key on its position entries, which
// would restore as NULL and trip the constraint, so transforms[3] backfills
// 'acquired' (the column DEFAULT, reproducing pre-ADR-0053 behaviour). The new
// monthly_reports columns are not a format change — a restore rematerialises
// reports from inputs and never carries report rows.
// v4 → v5 (#602, ADR-0052 §2): the four snapshot sections gained a `supersedes`
// column naming the snapshot a 0-value close row displaced. The column is
// nullable, so a v4 file loads without it — but "loads" is not "is correct":
// every termination in a v4 file would restore with no link, and its undo would
// silently hand back an earlier month's value. transforms[4] reconstructs the
// link from the rule it replaced (the displaced row's deleted_at equals the
// close row's created_at, both being the same transaction timestamp), which a
// v4 *full* file has everything needed for. A v4 **compacted** file is
// unrepairable — it never carried the displaced rows in the first place, which
// is the defect #602 fixes going forward.
//
// v5 → v6 (#790, ADR-0046 amendment): the users section lost carryover_date_mode,
// the per-user Carry-over date preference, when the column was dropped (migration
// 00018). A v5 file's users still carry the key; decoding into db.User, which no longer
// has the field, ignores it, so v5 files restore unchanged and
// transforms[5] has nothing to rewrite. The bump is for the other direction: a v6
// file has no such key, which an older build would restore as NULL into that
// build's NOT NULL column. ADR-0036 treats a change that can no longer represent
// something an older version could as destructive — it always bumps — so an older
// build refuses a v6 file (ErrFormatTooNew) instead of failing mid-restore.
const FormatVersion = 6

// Fidelity selects what a backup carries (ADR-0036).
type Fidelity string

const (
	// FidelityFull carries soft-deleted ("Recycle Bin") rows with deleted_at
	// intact — an exact round-trip of the source Household.
	FidelityFull Fidelity = "full"
	// FidelityCompacted carries live rows only — a clean snapshot of current
	// truth.
	FidelityCompacted Fidelity = "compacted"
)

// ParseFidelity maps a query/string value to a Fidelity, defaulting to full
// (the safe, lossless choice) for an empty or unknown value.
func ParseFidelity(s string) Fidelity {
	if s == string(FidelityCompacted) {
		return FidelityCompacted
	}
	return FidelityFull
}

// Envelope is the top-level backup artifact. Field order is the serialized
// order: header first, then the Household payload.
type Envelope struct {
	FormatVersion int            `json:"format_version"`
	ExportedAt    time.Time      `json:"exported_at"`
	Instance      string         `json:"instance"`  // the producing instance's public URL
	Fidelity      Fidelity       `json:"fidelity"`  // "full" | "compacted"
	Counts        map[string]int `json:"counts"`    // per-section row counts (import integrity)
	Household     HouseholdData  `json:"household"` // the payload

	// sourceFormatVersion is the file's format_version as read off disk, captured
	// before the transform chain migrates FormatVersion up to the current version
	// (#258). Unexported, so it is never marshaled — it is not part of the wire
	// format, only restore-preview signal (was this file made by an older build?).
	sourceFormatVersion int

	// presence is the keys each row of each section carries in the file, read
	// off the raw JSON (nil for an envelope not read from a file). A decoded
	// struct cannot tell an omitted key from a zero, which Validate must (see
	// restore_required.go).
	presence map[string]sectionKeys
}

// HouseholdData is the Household payload in **parents-before-children** order
// (ADR-0036): a child section never precedes its parent. This order is a frozen
// part of the format_version 1 contract — it is what lets a future importer
// stream the file in a single pass, resolving each child's foreign key against
// already-seen parents. Do not reorder without a format bump.
type HouseholdData struct {
	Household db.Household `json:"household"`
	Users     []db.User    `json:"users"`
	Tags      []db.Tag     `json:"tags"`

	// Positions: parent row then its subtype/extension detail.
	Assets       []db.Asset             `json:"assets"`
	BankAccounts []db.BankAccountDetail `json:"bank_accounts"`
	Properties   []db.PropertyDetail    `json:"properties"`
	Vehicles     []db.VehicleDetail     `json:"vehicles"`
	Liabilities  []db.Liability         `json:"liabilities"`
	Receivables  []db.Receivable        `json:"receivables"`
	Investments  []db.Investment        `json:"investments"`
	Stocks       []db.StockDetail       `json:"stocks"`
	MutualFunds  []db.MutualFundDetail  `json:"mutual_funds"`
	Bonds        []db.BondDetail        `json:"bonds"`
	Golds        []db.GoldDetail        `json:"golds"`
	TimeDeposits []db.TimeDepositDetail `json:"time_deposits"`

	// History: snapshots and the investment ledger, after their positions.
	AssetSnapshots         []db.AssetSnapshot         `json:"asset_snapshots"`
	LiabilitySnapshots     []db.LiabilitySnapshot     `json:"liability_snapshots"`
	ReceivableSnapshots    []db.ReceivableSnapshot    `json:"receivable_snapshots"`
	InvestmentSnapshots    []db.InvestmentSnapshot    `json:"investment_snapshots"`
	InvestmentTransactions []db.InvestmentTransaction `json:"investment_transactions"`

	// Standalone flows.
	Income         []db.Income        `json:"income"`
	FxRates        []db.FxRate        `json:"fx_rates"`
	InflationRates []db.InflationRate `json:"inflation_rates"`
}

// SectionCounts returns the per-section row counts keyed by the section's JSON
// name. It is the single source of truth for section names — the export stamps
// it into Envelope.Counts, and restore asserts the declared counts against a
// freshly-computed one for integrity (ADR-0036).
func (d *HouseholdData) SectionCounts() map[string]int {
	return map[string]int{
		"users":                   len(d.Users),
		"tags":                    len(d.Tags),
		"assets":                  len(d.Assets),
		"bank_accounts":           len(d.BankAccounts),
		"properties":              len(d.Properties),
		"vehicles":                len(d.Vehicles),
		"liabilities":             len(d.Liabilities),
		"receivables":             len(d.Receivables),
		"investments":             len(d.Investments),
		"stocks":                  len(d.Stocks),
		"mutual_funds":            len(d.MutualFunds),
		"bonds":                   len(d.Bonds),
		"golds":                   len(d.Golds),
		"time_deposits":           len(d.TimeDeposits),
		"asset_snapshots":         len(d.AssetSnapshots),
		"liability_snapshots":     len(d.LiabilitySnapshots),
		"receivable_snapshots":    len(d.ReceivableSnapshots),
		"investment_snapshots":    len(d.InvestmentSnapshots),
		"investment_transactions": len(d.InvestmentTransactions),
		"income":                  len(d.Income),
		"fx_rates":                len(d.FxRates),
		"inflation_rates":         len(d.InflationRates),
	}
}
