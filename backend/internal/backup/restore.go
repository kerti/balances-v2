package backup

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/kerti/balances-v2/backend/internal/db"
	"github.com/kerti/balances-v2/backend/internal/dbtime"
	"github.com/kerti/balances-v2/backend/internal/scaled"
)

// Restore-side sentinel errors. The HTTP layer (a later increment) maps each to
// an ADR-0027 error code; the UI copy lives in the frontend catalog (ADR-0036
// Presentation): INVALID_BACKUP_FILE, CORRUPT_BACKUP, BACKUP_FORMAT_TOO_NEW,
// NOT_A_MEMBER_OF_BACKUP, BACKUP_VALIDATION_FAILED.
var (
	// ErrInvalidBackupFile — not a recognizable backup (unparseable JSON, or a
	// version below 1).
	ErrInvalidBackupFile = errors.New("invalid backup file")
	// ErrCorruptBackup — the gzip stream is damaged/truncated (CRC) or a declared
	// section count doesn't match the payload.
	ErrCorruptBackup = errors.New("corrupt backup")
	// ErrFormatTooNew — the file's format_version is newer than this build speaks;
	// refuse rather than guess (ADR-0036).
	ErrFormatTooNew = errors.New("backup format too new")
	// ErrNotMemberOfBackup — the caller is not a member of the backup's household.
	ErrNotMemberOfBackup = errors.New("not a member of the backup household")
	// ErrValidationFailed — the object graph is internally inconsistent (a dangling
	// foreign key, a row in the wrong household).
	ErrValidationFailed = errors.New("backup validation failed")
	// ErrStrandsLocalMembers — the backup carries local-only members (no
	// google_sub) but this instance has local auth disabled, so restoring would
	// leave them permanently unable to sign in (no Google, no way to set a
	// password). Refuse rather than silently strand them; the operator is told to
	// enable BALANCES_AUTH_LOCAL_ENABLED (ADR-0039).
	ErrStrandsLocalMembers = errors.New("restore would strand local members")
)

// transformFunc migrates an envelope from format_version N to N+1, in place.
type transformFunc func(*Envelope) error

// transforms is the format-version migration chain (ADR-0036): key N migrates
// N→N+1.
//
// transforms[1] (v1→v2, #66) backfills bond_details.coupon_disposition: a v1 file
// predates the column, so each bond entry is missing the key (decodes to "") and
// would otherwise restore as NULL into a NOT NULL column. Defaulting to
// 'pays_out' reproduces the column DEFAULT and pre-#66 behaviour.
//
// transforms[2] (v2→v3, #412) backfills households.assumed_annual_inflation: a v2
// file predates the column, so the key is absent and decodes to the decimal zero
// value, which would restore as 0% (wrong) — or, once the column is NOT NULL,
// trip the constraint. Defaulting to 3.5 reproduces the column DEFAULT. A v2 file
// never carries a real value here, so "is zero" unambiguously means "absent".
// The new inflation_rates section needs no transform — a v2 file simply has none.
//
// transforms[3] (v3→v4, #594) backfills every position's entry_type — see
// entryTypeOrAcquired.
//
// transforms[4] (v4→v5, #602) rebuilds the close→displaced link on the four
// snapshot sections. A v4 file predates the `supersedes` column, so the key is
// absent and decodes to nil — which loads fine (the column is nullable) but
// would leave every termination in the file with no fallback, so its undo would
// silently hand back an earlier month's value. The link is reconstructed from
// the rule the column replaced; see linkDisplacedSnapshots.
//
// transforms[5] (v5→v6, #790) is a deliberate no-op: v6 dropped the users
// section's carryover_date_mode, and a v5 file's extra key is ignored on load
// (it decodes into db.User, which no longer has the field). It is registered
// because migrate() requires a transform for every step.
var transforms = map[int]transformFunc{
	1: func(e *Envelope) error {
		for i := range e.Household.Bonds {
			if e.Household.Bonds[i].CouponDisposition == "" {
				e.Household.Bonds[i].CouponDisposition = "pays_out"
			}
		}
		return nil
	},
	2: func(e *Envelope) error {
		if e.Household.Household.AssumedAnnualInflation.IsZero() {
			e.Household.Household.AssumedAnnualInflation = scaled.N4(decimal.NewFromFloat(3.5))
		}
		return nil
	},
	3: func(e *Envelope) error {
		for i := range e.Household.Assets {
			e.Household.Assets[i].EntryType = entryTypeOrAcquired(e.Household.Assets[i].EntryType)
		}
		for i := range e.Household.Liabilities {
			e.Household.Liabilities[i].EntryType = entryTypeOrAcquired(e.Household.Liabilities[i].EntryType)
		}
		for i := range e.Household.Receivables {
			e.Household.Receivables[i].EntryType = entryTypeOrAcquired(e.Household.Receivables[i].EntryType)
		}
		for i := range e.Household.Investments {
			e.Household.Investments[i].EntryType = entryTypeOrAcquired(e.Household.Investments[i].EntryType)
		}
		return nil
	},
	4: func(e *Envelope) error {
		linkDisplacedSnapshots(e.Household.AssetSnapshots,
			func(s *db.AssetSnapshot) closeLinkView {
				return closeLinkView{s.ID, s.AssetID, s.YearMonth.Time, s.Amount.Decimal, s.CreatedAt, s.DeletedAt, s.Supersedes != nil}
			},
			func(s *db.AssetSnapshot, id uuid.UUID) { s.Supersedes = &id })
		linkDisplacedSnapshots(e.Household.LiabilitySnapshots,
			func(s *db.LiabilitySnapshot) closeLinkView {
				return closeLinkView{s.ID, s.LiabilityID, s.YearMonth.Time, s.Amount.Decimal, s.CreatedAt, s.DeletedAt, s.Supersedes != nil}
			},
			func(s *db.LiabilitySnapshot, id uuid.UUID) { s.Supersedes = &id })
		linkDisplacedSnapshots(e.Household.ReceivableSnapshots,
			func(s *db.ReceivableSnapshot) closeLinkView {
				return closeLinkView{s.ID, s.ReceivableID, s.YearMonth.Time, s.Amount.Decimal, s.CreatedAt, s.DeletedAt, s.Supersedes != nil}
			},
			func(s *db.ReceivableSnapshot, id uuid.UUID) { s.Supersedes = &id })
		linkDisplacedSnapshots(e.Household.InvestmentSnapshots,
			func(s *db.InvestmentSnapshot) closeLinkView {
				return closeLinkView{s.ID, s.InvestmentID, s.YearMonth.Time, s.Amount.Decimal, s.CreatedAt, s.DeletedAt, s.Supersedes != nil}
			},
			func(s *db.InvestmentSnapshot, id uuid.UUID) { s.Supersedes = &id })
		return nil
	},
	5: func(_ *Envelope) error { return nil },
}

// closeLinkView is the group-agnostic slice of a snapshot row transforms[4]
// needs to rebuild the close→displaced link on a pre-#602 file.
type closeLinkView struct {
	id      uuid.UUID
	parent  uuid.UUID
	month   time.Time
	amount  decimal.Decimal
	created dbtime.Instant
	deleted dbtime.Instant
	hasLink bool
}

// linkDisplacedSnapshots reconstructs `supersedes` on one snapshot section using
// the rule that predates the column: a terminal flip archived the live row and
// inserted the 0-value close row in the *same transaction*, so the archived
// row's deleted_at equals the close row's created_at exactly. Zero-amount
// candidates are excluded on the archived side — such a row is a close row from
// an earlier terminate/un-terminate cycle, and pointing at it would resurrect a
// 0 (the thing INV-LIFECYCLE-04 forbids). A row that already declares a link is
// left alone, so this is safe to run over a file that has some.
//
// Only one archived row can match a given (parent, month, timestamp): a
// transaction timestamp is unique per flip and only one live snapshot can exist
// per position-month.
func linkDisplacedSnapshots[T any](rows []T, view func(*T) closeLinkView, link func(*T, uuid.UUID)) {
	type key struct {
		parent uuid.UUID
		month  int64
		at     int64
	}
	archived := make(map[key]uuid.UUID, len(rows))
	for i := range rows {
		v := view(&rows[i])
		if !v.deleted.Valid || v.amount.IsZero() {
			continue
		}
		archived[key{v.parent, v.month.Unix(), v.deleted.Time.UnixNano()}] = v.id
	}
	for i := range rows {
		v := view(&rows[i])
		if v.deleted.Valid || v.hasLink || !v.amount.IsZero() || !v.created.Valid {
			continue
		}
		if id, ok := archived[key{v.parent, v.month.Unix(), v.created.Time.UnixNano()}]; ok {
			link(&rows[i], id)
		}
	}
}

// entryTypeOrAcquired backfills transforms[3]'s absent entry_type. A v3 file
// predates the column, so the key is missing on every position and decodes to
// "", which would restore as an empty string into a column that only accepts the
// entry types. 'acquired' is the column DEFAULT and reproduces pre-ADR-0053
// behaviour, so a restored Household's months are unchanged; declaring a
// Position `newly_tracked` stays a deliberate act (ADR-0053 §7).
func entryTypeOrAcquired(s string) string {
	if s == "" {
		return "acquired"
	}
	return s
}

// maxDecompressedBackup caps the decompressed size of a gzipped backup. The
// upload itself is already capped at 50 MB compressed (maxRestoreUpload in
// restore_handler.go), but gzip ratios around 1000:1 mean that alone doesn't
// bound the decompressed size — a small compressed payload can still expand
// to tens of GB and OOM the process. 500 MB decompressed is generous headroom
// over the KB-to-MB realistic Household (ADR-0036) while still bounding memory.
const maxDecompressedBackup = 500 << 20 // 500 MB

// Parse reads a backup artifact (gzip or plain JSON), decodes the envelope,
// migrates it to the current format_version, and verifies integrity. It does not
// touch the database — preview and commit both start here.
func Parse(r io.Reader) (*Envelope, error) {
	return parseWith(r, FormatVersion, transforms, maxDecompressedBackup)
}

// parseWith is Parse with the target format version, transform chain, and
// decompression ceiling injected rather than read from the package globals.
// Product code always parses against the build's FormatVersion, the real
// (empty-at-v1) transforms, and maxDecompressedBackup via Parse; the seam
// exists so the test suite can prove an older file migrates into a *newer*
// importer — the genuine "v1 file into a v2 system" proof (#177) — and can
// exercise the gzip-bomb ceiling (#359) with a tiny payload instead of
// actually allocating hundreds of MB per test run.
func parseWith(r io.Reader, target int, chain map[int]transformFunc, ceiling int64) (*Envelope, error) {
	br := bufio.NewReader(r)
	gzipped := false
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gzipped = true
	}

	var raw []byte
	var err error
	if gzipped {
		gz, e := gzip.NewReader(br)
		if e != nil {
			return nil, fmt.Errorf("%w: %v", ErrCorruptBackup, e)
		}
		defer func() { _ = gz.Close() }()
		// ReadAll forces the gzip trailer (CRC + length) to be verified, so a
		// truncated/corrupt file surfaces here rather than as silent short data.
		// The LimitReader bounds decompression (gzip-bomb defense, #359): a
		// stream that hits the +1 sentinel byte is treated the same as any
		// other corrupt backup, rather than being read unbounded into memory.
		limited := io.LimitReader(gz, ceiling+1)
		if raw, err = io.ReadAll(limited); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCorruptBackup, err)
		}
		if int64(len(raw)) > ceiling {
			return nil, fmt.Errorf("%w: decompressed backup exceeds %d bytes", ErrCorruptBackup, ceiling)
		}
	} else {
		if raw, err = io.ReadAll(br); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
		}
	}

	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}
	presence, err := readPresence(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidBackupFile, err)
	}
	env.presence = presence
	// Remember the on-disk version before migrate() rewrites FormatVersion to the
	// current one, so the preview can tell the operator their file was upgraded (#258).
	env.sourceFormatVersion = env.FormatVersion
	if err := migrate(&env, target, chain); err != nil {
		return nil, err
	}
	if err := assertCounts(&env); err != nil {
		return nil, err
	}
	return &env, nil
}

// migrate runs the transform chain from the file's format_version up to target,
// refusing a newer (> target) or sub-1 version (ADR-0036). target is the
// importer's format version (FormatVersion in production) and chain is the
// registry of N→N+1 transforms; both are passed in so the test suite can drive
// a synthetic target/chain without touching the product globals.
func migrate(env *Envelope, target int, chain map[int]transformFunc) error {
	if env.FormatVersion < 1 {
		return fmt.Errorf("%w: format_version %d", ErrInvalidBackupFile, env.FormatVersion)
	}
	if env.FormatVersion > target {
		return fmt.Errorf("%w: file is v%d, this app speaks v%d", ErrFormatTooNew, env.FormatVersion, target)
	}
	for v := env.FormatVersion; v < target; v++ {
		fn, ok := chain[v]
		if !ok {
			return fmt.Errorf("%w: no transform for v%d→v%d", ErrValidationFailed, v, v+1)
		}
		if err := fn(env); err != nil {
			return fmt.Errorf("%w: v%d→v%d: %v", ErrValidationFailed, v, v+1, err)
		}
		env.FormatVersion = v + 1
	}
	return nil
}

// assertCounts checks every declared per-section count against the actual
// payload (ADR-0036 integrity guard). A nil/absent Counts map is permitted (a
// hand-made or pre-counts file) and simply skips the check.
func assertCounts(env *Envelope) error {
	actual := env.Household.SectionCounts()
	for name, want := range env.Counts {
		if got := actual[name]; got != want {
			return fmt.Errorf("%w: section %q declared %d, found %d", ErrCorruptBackup, name, want, got)
		}
	}
	return nil
}

// Summary is the non-destructive preview returned before a restore commits — the
// counts erased/loaded and the household name drive the confirmation screen.
type Summary struct {
	HouseholdName string `json:"household_name"`
	// FormatVersion is the version after migration (the version this build now
	// holds the data at); SourceFormatVersion is the file's on-disk version. When
	// Source < FormatVersion the file was made by an older build and upgraded on
	// the way in (#258) — the preview surfaces a reassurance note.
	FormatVersion       int            `json:"format_version"`
	SourceFormatVersion int            `json:"source_format_version"`
	Fidelity            Fidelity       `json:"fidelity"`
	Counts              map[string]int `json:"counts"`
}

// Caller is the live-authenticated user attempting a restore, reduced to the
// identity the membership guard and post-restore continuity need. GoogleSub is
// nil for a local (password) account (ADR-0039); Email is the match key for such
// a caller. HouseholdID is the caller's current household — the one the wipe
// empties — and UserID is their current (bootstrap) row, the source of the
// carried local credential.
type Caller struct {
	HouseholdID uuid.UUID
	UserID      uuid.UUID
	GoogleSub   *string
	Email       string
}

// Validate runs the full pre-commit checks: the object graph is internally
// consistent, every decimal fits its column, and the caller is a member of the
// backup's household (the security guard — you can only restore a household you
// belong to). Returns the preview Summary on success.
func Validate(env *Envelope, caller Caller) (*Summary, error) {
	// Every key a row cannot do without is in the file (restore_required.go). First,
	// so an omitted key is reported as that and not as the dangling reference or
	// the zero figure it would otherwise decode to.
	if err := validateRequiredKeys(env); err != nil {
		return nil, err
	}
	if err := validateGraph(env); err != nil {
		return nil, err
	}
	// Every decimal fits its column (ADR-0060 R1), checked here, before any wipe.
	if err := validateDecimals(env); err != nil {
		return nil, err
	}
	if _, ok := matchCaller(env, caller); !ok {
		return nil, ErrNotMemberOfBackup
	}
	return &Summary{
		HouseholdName:       env.Household.Household.DisplayName,
		FormatVersion:       env.FormatVersion,
		SourceFormatVersion: env.sourceFormatVersion,
		Fidelity:            env.Fidelity,
		Counts:              env.Household.SectionCounts(),
	}, nil
}

// matchCaller finds the backup User row that IS the caller and returns its
// backup UUID (the restored user's original id) — the membership guard
// (ADR-0036/ADR-0039). A Google caller (GoogleSub set) matches by google_sub
// only: it is Google's immutable subject id, whereas email is mutable and can be
// reassigned, so trusting it for a Google account would be a (narrow)
// impersonation hole. A local caller (GoogleSub nil, ADR-0039) has no sub, so
// matches by email — the null-sub branch ADR-0036 foresaw; a Google-origin row
// is a valid target (the blessed Google→local migration path). Confidentiality
// still rests on possession of the backup file, not on the email match.
func matchCaller(env *Envelope, caller Caller) (uuid.UUID, bool) {
	for _, u := range env.Household.Users {
		if caller.GoogleSub != nil {
			if u.GoogleSub != nil && *u.GoogleSub == *caller.GoogleSub {
				return u.ID, true
			}
			continue
		}
		if caller.Email != "" && u.Email == caller.Email {
			return u.ID, true
		}
	}
	return uuid.Nil, false
}

// checkStranding refuses a backup that would leave local-only members unable to
// ever sign in (ADR-0039). A member with no google_sub can only authenticate via
// a local password; on an instance with local auth disabled they have no Google
// identity and no way to set one, so a restore would strand them permanently. We
// guard rather than silently proceed — the operator is directed to enable local
// auth. When local auth is enabled (or the backup has no local members), there
// is nothing to strand.
func checkStranding(env *Envelope, authLocalEnabled bool) error {
	if authLocalEnabled {
		return nil
	}
	for _, u := range env.Household.Users {
		if u.GoogleSub == nil {
			return ErrStrandsLocalMembers
		}
	}
	return nil
}

// validateGraph checks referential integrity across the payload: every position
// belongs to the backup's household, every owner/tag reference resolves to a
// user/tag in the payload, and every detail/snapshot/ledger row points at a
// position present in the payload. A future streaming importer would do the same
// checks against resident parent-id sets (ADR-0036).
func validateGraph(env *Envelope) error {
	h := &env.Household
	hid := h.Household.ID

	users := idSet(h.Users, func(u db.User) uuid.UUID { return u.ID })
	tags := idSet(h.Tags, func(t db.Tag) uuid.UUID { return t.ID })

	for _, u := range h.Users {
		if u.HouseholdID != hid {
			return wrongHousehold("user", u.ID)
		}
	}

	assets := idSet(h.Assets, func(a db.Asset) uuid.UUID { return a.ID })
	investments := idSet(h.Investments, func(i db.Investment) uuid.UUID { return i.ID })
	liabilities := idSet(h.Liabilities, func(l db.Liability) uuid.UUID { return l.ID })
	receivables := idSet(h.Receivables, func(r db.Receivable) uuid.UUID { return r.ID })

	// Positions: in-household, owner+tag resolvable.
	for _, a := range h.Assets {
		if a.HouseholdID != hid {
			return wrongHousehold("asset", a.ID)
		}
		if !optIn(users, a.SoleOwnerUserID) {
			return danglingRef("asset", a.ID, "sole_owner_user_id")
		}
		if !optIn(tags, a.TagID) {
			return danglingRef("asset", a.ID, "tag_id")
		}
	}
	for _, i := range h.Investments {
		if i.HouseholdID != hid {
			return wrongHousehold("investment", i.ID)
		}
		if !optIn(users, i.SoleOwnerUserID) {
			return danglingRef("investment", i.ID, "sole_owner_user_id")
		}
		if !optIn(tags, i.TagID) {
			return danglingRef("investment", i.ID, "tag_id")
		}
		if !optIn(investments, i.RolledFromInvestmentID) {
			return danglingRef("investment", i.ID, "rolled_from_investment_id")
		}
	}
	for _, l := range h.Liabilities {
		if l.HouseholdID != hid {
			return wrongHousehold("liability", l.ID)
		}
		if !optIn(users, l.SoleOwnerUserID) {
			return danglingRef("liability", l.ID, "sole_owner_user_id")
		}
		if !optIn(tags, l.TagID) {
			return danglingRef("liability", l.ID, "tag_id")
		}
	}
	for _, r := range h.Receivables {
		if r.HouseholdID != hid {
			return wrongHousehold("receivable", r.ID)
		}
		if !optIn(users, r.SoleOwnerUserID) {
			return danglingRef("receivable", r.ID, "sole_owner_user_id")
		}
		if !optIn(tags, r.TagID) {
			return danglingRef("receivable", r.ID, "tag_id")
		}
	}

	for _, t := range h.Tags {
		if t.HouseholdID != hid {
			return wrongHousehold("tag", t.ID)
		}
	}

	// Detail tables point at their position.
	for _, d := range h.BankAccounts {
		if !assets[d.AssetID] {
			return danglingRef("bank_account", d.AssetID, "asset_id")
		}
	}
	for _, d := range h.Properties {
		if !assets[d.AssetID] {
			return danglingRef("property", d.AssetID, "asset_id")
		}
	}
	for _, d := range h.Vehicles {
		if !assets[d.AssetID] {
			return danglingRef("vehicle", d.AssetID, "asset_id")
		}
	}
	for _, d := range h.Stocks {
		if !investments[d.InvestmentID] {
			return danglingRef("stock", d.InvestmentID, "investment_id")
		}
	}
	for _, d := range h.MutualFunds {
		if !investments[d.InvestmentID] {
			return danglingRef("mutual_fund", d.InvestmentID, "investment_id")
		}
	}
	for _, d := range h.Bonds {
		if !investments[d.InvestmentID] {
			return danglingRef("bond", d.InvestmentID, "investment_id")
		}
	}
	for _, d := range h.Golds {
		if !investments[d.InvestmentID] {
			return danglingRef("gold", d.InvestmentID, "investment_id")
		}
	}
	for _, d := range h.TimeDeposits {
		if !investments[d.InvestmentID] {
			return danglingRef("time_deposit", d.InvestmentID, "investment_id")
		}
	}

	// Snapshots + ledger point at their position.
	for _, s := range h.AssetSnapshots {
		if !assets[s.AssetID] {
			return danglingRef("asset_snapshot", s.ID, "asset_id")
		}
	}
	for _, s := range h.LiabilitySnapshots {
		if !liabilities[s.LiabilityID] {
			return danglingRef("liability_snapshot", s.ID, "liability_id")
		}
	}
	for _, s := range h.ReceivableSnapshots {
		if !receivables[s.ReceivableID] {
			return danglingRef("receivable_snapshot", s.ID, "receivable_id")
		}
	}
	for _, s := range h.InvestmentSnapshots {
		if !investments[s.InvestmentID] {
			return danglingRef("investment_snapshot", s.ID, "investment_id")
		}
	}
	for _, tx := range h.InvestmentTransactions {
		if !investments[tx.InvestmentID] {
			return danglingRef("investment_transaction", tx.ID, "investment_id")
		}
	}

	// Standalone flows.
	for _, in := range h.Income {
		if in.HouseholdID != hid {
			return wrongHousehold("income", in.ID)
		}
		if !optIn(users, in.SoleOwnerUserID) {
			return danglingRef("income", in.ID, "sole_owner_user_id")
		}
	}
	for _, fx := range h.FxRates {
		if fx.HouseholdID != hid {
			return wrongHousehold("fx_rate", fx.ID)
		}
	}
	return nil
}

func idSet[T any](xs []T, key func(T) uuid.UUID) map[uuid.UUID]bool {
	m := make(map[uuid.UUID]bool, len(xs))
	for _, x := range xs {
		m[key(x)] = true
	}
	return m
}

// optIn reports whether an optional foreign key is either unset or resolves to a
// member of the set.
func optIn(set map[uuid.UUID]bool, id *uuid.UUID) bool {
	return id == nil || set[*id]
}

func wrongHousehold(kind string, id uuid.UUID) error {
	return fmt.Errorf("%w: %s %s belongs to a different household", ErrValidationFailed, kind, id)
}

func danglingRef(kind string, id uuid.UUID, field string) error {
	return fmt.Errorf("%w: %s %s has an unresolved %s", ErrValidationFailed, kind, id, field)
}
