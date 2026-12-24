// Package errs holds the cross-package sentinel error variables. It is a leaf
// dependency: no other internal/* package depends on anything from here, so
// any package can import it without creating an import cycle. The position-
// group repos in internal/repo re-export these for compatibility (so call
// sites continue to write `repo.ErrNotFound`), and internal/httperr imports
// them directly to map sentinels to wire codes per ADR-0027.
//
// New sentinels go here. Add a re-export line in internal/repo/errors.go if
// you want the legacy `repo.ErrFoo` spelling to keep working at the call
// sites; otherwise consumers can also import this package directly.
package errs

import "errors"

var (
	// ErrUnauthenticated is returned when a repository method runs without a
	// user attached to the request context. Handlers are gated by RequireAuth,
	// so this is unreachable through the HTTP path — HTTP packages intentionally
	// don't map it and let it fall through to 500 (a misconfigured route is a
	// server bug, not a client error). Kept here for defense in depth in case
	// the repo is ever called from a non-HTTP entrypoint.
	ErrUnauthenticated = errors.New("repo: no user in request context")

	// ErrNotFound is returned when a query that expected a single row found
	// none — either the row genuinely doesn't exist or it belongs to a
	// different Household (the SQL filter makes the two cases indistinguishable
	// from the caller's perspective, which is intentional).
	ErrNotFound = errors.New("repo: not found")

	// ErrInvalidSnapshotShape is returned when an Investment snapshot mutation
	// supplies a value-column combination that violates the subtype's expected
	// shape (per ADR-0022). Stock/MutualFund/Gold require quantity+price_per_unit
	// and reject accrued_interest; Bond/TimeDeposit require accrued_interest
	// and reject quantity+price_per_unit. The DB's CHECK constraint catches
	// rows that satisfy no shape; this error catches rows that pick the wrong
	// shape for their parent's subtype (which the DB can't see).
	ErrInvalidSnapshotShape = errors.New("repo: invalid investment snapshot shape for subtype")

	// ErrInvalidTransactionType is returned when an Investment transaction
	// mutation asks for a transaction_type the parent's subtype doesn't
	// support (e.g., Coupon on a Stock, Buy on a TimeDeposit). The DB-level
	// CHECK enforces shape-vs-type consistency; this error enforces the
	// subtype-vs-type compatibility matrix (which the DB can't see).
	ErrInvalidTransactionType = errors.New("repo: invalid transaction type for subtype")

	// ErrInvalidTransactionShape is returned when an Investment transaction
	// mutation supplies a value-column combination that doesn't match its
	// declared transaction_type (e.g., Buy without quantity, Maturity
	// without principal_disposition). Caught at the repo layer with a
	// human-readable message; the DB CHECK would also reject these but
	// later in the call.
	ErrInvalidTransactionShape = errors.New("repo: invalid transaction shape for type")

	// ErrInvalidLifecycle is returned when a Position lifecycle mutation
	// supplies a status the group doesn't define, or violates the
	// status/terminated_at biconditional (per ADR-0009: a non-active Position
	// must carry a terminated_at, an active one must not). The DB CHECK
	// (migration 00012) backs the date half; this error catches both halves
	// at the repo layer with a human-readable message and a clean 400.
	ErrInvalidLifecycle = errors.New("repo: invalid position lifecycle")

	// ErrFxRateExists is returned when creating an FX rate that collides with an
	// existing (household, year_month, currency) row — the identity is unique,
	// so the caller should edit the existing rate instead. Mapped to 409.
	ErrFxRateExists = errors.New("repo: fx rate already exists for that month and currency")

	// ErrInflationRateExists is returned when creating an inflation rate that
	// collides with an existing (household, year_month) row — the identity is
	// unique, so the caller should edit the existing rate instead. Mapped to 409.
	ErrInflationRateExists = errors.New("repo: inflation rate already exists for that month")

	// ErrForeignPositionsExist is returned when turning multi-currency off while
	// positions denominated in a non-reporting currency still exist (their
	// values would silently be treated as reporting currency). Mapped to 409.
	ErrForeignPositionsExist = errors.New("repo: foreign-currency positions exist")

	// ErrPositionNotActive is returned when a transaction is created against an
	// Investment whose status is no longer 'active' — most notably after a
	// Maturity transaction flips it to 'matured' (ADR-0009: Maturity is
	// terminal). Mapped to 409 Conflict: the request is well-formed but the
	// position's state forbids it.
	ErrPositionNotActive = errors.New("repo: position is not active")

	// ErrTagNameExists is returned when creating or renaming a Tag to a name
	// that already exists (case-insensitive) among the household's living
	// Tags — the (household, lower(name)) partial unique index. Mapped to 409.
	ErrTagNameExists = errors.New("repo: tag name already exists")

	// ErrInvalidRolloverLink is returned when manually linking a matured deposit
	// to its rollover successor (issue #65) would form an illegal chain: the two
	// are the same position, the successor is already rolled over from somewhere,
	// the source already has a successor, or the link would close a direct cycle.
	// Mapped to 409 Conflict — the request is well-formed but the positions'
	// current rollover state forbids it.
	ErrInvalidRolloverLink = errors.New("repo: invalid rollover link")

	// ErrSnapshotDateOutsideMonth is returned when a snapshot's as_of_date
	// (statement date) falls outside its year_month's calendar month. The DB
	// CHECK constraint <table>_as_of_in_month (migration 00003) enforces it
	// across all four snapshot tables on INSERT and UPDATE; the repo maps the
	// resulting check_violation to this sentinel. Mapped to 400.
	ErrSnapshotDateOutsideMonth = errors.New("repo: snapshot as_of_date outside its year_month")

	// ErrInvalidDepositTerm is returned when a TimeDeposit's maturity_date is
	// not strictly after its placement_date — the term window would be empty or
	// inverted (issue #62). The DB CHECK time_deposit_details_maturity_after_
	// placement (migration 00004) backs this; the repo catches it first for a
	// human-readable 400.
	ErrInvalidDepositTerm = errors.New("repo: time deposit maturity_date must be after placement_date")

	// ErrOutsideDepositTerm is returned when a TimeDeposit snapshot or
	// transaction falls outside the deposit's term window [placement_date,
	// maturity_date] — a snapshot whose month is before placement or after
	// maturity, the Maturity event dated outside the term, or a term edit that
	// would strand existing history outside the new window (issue #62). The
	// confinement spans two tables, so it is enforced in the repo, not by a
	// CHECK. Mapped to 400.
	ErrOutsideDepositTerm = errors.New("repo: entry falls outside the time deposit's term")

	// ErrInvalidBondTerm is returned when a bond's maturity_date is not strictly
	// after its earliest Buy — the term window [earliest Buy, maturity] would be
	// empty or inverted (#574). A bond has no placement column; its term opens at
	// the earliest live Buy, so the rule is enforced in the repo against the
	// ledger, never by a CHECK. Mapped to 400.
	ErrInvalidBondTerm = errors.New("repo: bond maturity_date must be after its earliest Buy")

	// ErrOutsideBondTerm is returned when a bond snapshot or transaction falls
	// outside [earliest Buy, maturity_date], or when editing/deleting the earliest
	// Buy, or editing the maturity, would strand existing history outside the new
	// window (#574). Mapped to 400.
	ErrOutsideBondTerm = errors.New("repo: entry falls outside the bond's term")

	// ErrSnapshotMonthExists is returned when creating a snapshot for a
	// (position, year_month) that already has a live one — the partial unique
	// index `<table>_year_month_idx` (migration 00001, WHERE deleted_at IS
	// NULL) enforces one snapshot per month across all four position-group
	// snapshot tables. The caller should edit or delete the existing snapshot
	// instead of creating a second one. Mapped to 409 (#395).
	ErrSnapshotMonthExists = errors.New("repo: a snapshot already exists for that month")

	// ErrUndoSlotTaken is returned when an Undo would restore a soft-deleted row
	// into a slot that something else has filled in the meantime: the same
	// snapshot month, FX-rate month+currency or inflation-rate month.
	// The live partial unique index (WHERE deleted_at IS NULL) raises it; the
	// restore changes nothing. Mapped to 409 (ADR-0058 §2).
	ErrUndoSlotTaken = errors.New("repo: undo target's slot has been taken")

	// ErrUndoReplacementChanged is returned by a snapshot undo-replace when the
	// row that replaced the archived one is no longer the live row for that slot
	// (edited again, deleted, or not the original's slot at all). Restoring over
	// it would discard a later change, so nothing is touched. Mapped to 409
	// (ADR-0058 §2).
	ErrUndoReplacementChanged = errors.New("repo: undo target's replacement has changed")

	// ErrSnapshotCloseNotMovable is returned when a move names a Position's close
	// snapshot, the 0-value reading its terminal flip wrote at the termination
	// month (ADR-0052 §2). Moving it would leave the Position terminated with no
	// close row. Mapped to 409.
	ErrSnapshotCloseNotMovable = errors.New("repo: a close snapshot can't be moved")

	// ErrSnapshotMoveSameMonth is returned when a move's target month is the
	// snapshot's own month, which would be a no-op. Mapped to 400.
	ErrSnapshotMoveSameMonth = errors.New("repo: snapshot is already in that month")

	// ErrValueOutOfRange is returned when a decimal is outside its column's range
	// (ADR-0060 R1): an input past the 12/10-digit cap, a derived product that
	// overflows, an out-of-range purity. The application owns the range, so this
	// is raised from Go, never read off the database; the wire answers it 422
	// VALUE_OUT_OF_RANGE with none of the figure's text. internal/scaled's
	// ErrOutOfRange is this value, so errors.Is matches either spelling.
	ErrValueOutOfRange = errors.New("repo: value out of range")
)
