# Zone: CONTRACT

The **HTTP error-envelope contract** (`internal/httperr`, ADR-0027). Every 4xx/5xx
from an `internal/*` handler ships a typed `Envelope{Code, Args?}` the frontend
looks up in the react-i18next `errors:code.<CODE>` catalog (ADR-0026) — the wire
carries **no `message` field**, so a raw DB / internal error string never reaches
the client. This zone owns the **wire failure contract**: the same risk shape as a
leak (an unmapped error spilling schema/SQL internals) and a false-state (a
conflict that reads as success or the wrong status). It is the error twin of the
success-path zones. The OAuth callback redirect flow and the dev-only mock-OIDC
subcommand are the documented exceptions that keep plain `http.Error` bodies and
are out of scope here. Rows 01-04 are test-backed in
`internal/httperr/httperr_test.go` (annotation work, not new tests); row 05 by the
frontend `catalogs.test.ts`, which reads `codes.go` (#782).
Source: ADR-0027 (error envelope), ADR-0026 (the i18n catalog the codes key into).

| ID | Invariant | Source | Severity |
|----|-----------|--------|----------|
| INV-CONTRACT-01 | Unknown error never leaks — `WriteRepo` maps an *unrecognised* error to `CodeInternal` / 500 and `slog.Error`s the raw `err` **server-side only**; the wire envelope carries the code with `Args` nil, never the raw string. The info-disclosure guard: a regression that echoed `err.Error()` to the client would leak schema / SQL / internal detail. `errs.ErrUnauthenticated` is deliberately *unmapped* → 500 (not 401), because every route is `RequireAuth`-gated so a userless repo call is a server bug, not a client 401. Covered by `TestWriteRepo_unknownErrorMapsToInternal` / `TestWriteRepo_unauthenticatedFallsThrough` | ADR-0027 | High |
| INV-CONTRACT-02 | Sentinel→code+status fidelity — each repo sentinel maps to its stable wire `Code` and the *correct* HTTP status (404 not-found, 409 conflict, 400 bad-shape), resolved through `errors.Is` so a wrapped sentinel (`fmt.Errorf("...: %w", errs.ErrNotFound)`) still maps. A conflict that read as 200/404 is a false-state. Covered by `TestWriteRepo_sentinelMapping` / `TestWriteRepo_wrappedSentinel` | ADR-0027 | High |
| INV-CONTRACT-03 | Envelope shape is code-only — `Write` emits `{"code": ...}` with `Args` **omitted when nil** (never `"args":null`) and no `message` field, the exact shape the i18n catalog lookup depends on; `Content-Type: application/json`. Covered by `TestWrite_envelope` / `TestWrite_argsOmittedWhenNil` | ADR-0027 / ADR-0026 | Medium |
| INV-CONTRACT-04 | Validation reports the wire field, not the Go name — `WriteValidation` surfaces `args.field` as the JSON tag (`amount`, not `Amount`) + `args.rule` as the validator tag that fired (`required`, `oneof`), so the frontend catalog keys on stable snake_case names; a non-validator error falls through to `CodeInternal` / 500. An untagged field falls back to the Go name (safety-net, locked so a contributor doesn't silently leak it). Covered by `TestWriteValidation_envelopeFromFirstFieldError` / `_oneofTagSurfaces` / `_nonValidatorErrorMapsToInternal` / `TestNewValidator_untaggedFieldFallsBackToGoName` | ADR-0027 | Medium |
| INV-CONTRACT-05 | Every wire error code has copy in both locales — each `Code` constant in `internal/httperr/codes.go` has a `code.<CODE>` entry in `locales/en/errors.json` and `locales/id/errors.json`; a code with no entry makes `errorMessage` fall through to the generic UNKNOWN line, so the user sees "Something went wrong" for a failure the server named. Covered by `catalogs.test.ts` (reads `codes.go`) | ADR-0027 / ADR-0026 | Medium |
| INV-CONTRACT-06 | A number too wide for its column is a client error, not a crash — the **application** owns the range (ADR-0060 R1, `internal/scaled`), never the database. A request decimal outside its column's range (money and a price: 12 integer digits; a quantity, a percentage rate, an FX rate: 10; gold purity: `0 < x <= 1`) fails its `money` / `dec8` / `purity` validator tag, a derived quantity × price product wider than the amount column is refused by `snapshotamount.QuantityPriceChecked`, and a CSV/workbook cell past its range is a row error naming the column; the first two answer in `WriteValidation` / `WriteRepo` as **422 `VALUE_OUT_OF_RANGE`** with `Args` nil and none of the figure's or any database's text on the wire, for every write that reaches them (a Buy/Sell, a snapshot, a bulk row, the derived proceeds of a sale on termination — which rolls the whole termination back, so the position stays active and no transaction is stored). The refused values are ones the old Postgres column still held (13 to 16 digits), so a pass proves Go answered, and Postgres `22003` is no longer read (it would be a 500). A new decimal field with no range tag fails `TestEveryHandlerDecimalCarriesARangeTag`. The three clients that read a 422 as *data* (the snapshot importer, the create-from-file importer, the bulk monthly entry) throw this envelope instead, so it reaches the error path rather than being parsed as a per-row result. Covered by `TestWriteRepo_numericOutOfRange`, `TestWriteValidation_decimalRange`, `TestEveryHandlerDecimalCarriesARangeTag`, `TestInvestmentHandlers_ValueOutOfRange` and the per-group `*_ValueOutOfRange` handler tests (raw `COUNT(*)`), `TestParse_ValuesPastTheColumnRangeAreRowErrors`, `snapshotImport.test.ts` and `useBulkEntry.test.tsx`; the copy half is INV-CONTRACT-05 | ADR-0027, ADR-0011, ADR-0060, #991 | Medium |
| INV-CONTRACT-07 | A decimal is **exactly representable in its column's scaled integer** (ADR-0060 R1): the scale-4 and scale-8 Go types (`scaled.Fixed4` / `Fixed8`) round-trip decimal → stored integer → decimal exactly (zero, negative, the `int64` ends), quantise **half away from zero** (what `NUMERIC` did, both signs, carrying into the integer part), refuse what does not fit `int64` and what is past its column's range (one past each range, both signs; a value that rounds *into* the refusal is refused), and the exact constructors refuse a digit past the scale instead of rounding it. The only `int64` arithmetic is the overflow-checked ×10 of the conversion, and an absurd exponent costs nothing. The frontend's input caps (12 integer digits money, 10 quantity/rate, 5 inflation) are the same table. Covered by `TestFixed_*`, `TestKind_*`, `TestQuantityPriceChecked`, and `format.test.ts` / `NumericInput.test.tsx` for the caps | ADR-0060 R1, ADR-0011 | High |
| INV-CONTRACT-08 | The **range table is encoded once** and is the schema's: `scaled.Columns` names every decimal column (67: 14 money inputs, 42 materialised `monthly_reports` figures, 8 eight-decimal, 2 inflation, purity) with its scale and range, the single source slice 6's range `CHECK`s and schema test consume. A numeric column Postgres has that the table lacks, or a scale that disagrees, fails the build, so no column reaches the swap without a range. Covered by `TestColumns_matchThePostgresSchema`, `TestColumns_countsMatchTheADR` | ADR-0060 R1 | High |

> _Zone at 8/8. Grows when a new failure surface lands that doesn't fit
> the envelope (e.g. a streaming endpoint, a non-JSON download error path); until
> then every `internal/*` handler funnels through `httperr.Write*` and is covered
> by the rows above._

---

## After CONTRACT — the floor (read before seeding a zone 20)

CONTRACT is the **intended last zone of this push**. The Critical/High
correctness-and-leak surface is fully mapped by zones 01–18; everything past
CONTRACT is the long tail where severity drops to Medium and overlap with
existing zones rises. Two slices still genuinely clear the catalog bar (silent
corruption / leaked-or-false state) and are **deliberately deferred, not
forgotten** — seed them only if the matrix is being driven to provable
completeness:

- **AUTOSAVE / FEEDBACK** (ADR-0032, frontend-native) — buttonless controls
  (Tag dropdown, Language/Appearance selects) fire-and-forget a mutation; a
  *silently* failed autosave leaves the non-technical user believing a choice
  stuck when it didn't (false-state / silent data loss for the exact audience
  ADR-0021 targets). A `sonner` toast surface + per-control `onError` exist
  (`SettingsScreen.tsx`, `DetailTagControl.tsx`, the `use*` hooks) → annotatable
  via component tests or an `@smoke` spec. Medium.
- **PRECISION** (ADR-0011) — money at 4 decimals / qty+fx at 8, stored as scaled integers (ADR-0060 R1), storage
  **never rounds** (half-up only at the display boundary). Distinct slice = the
  Go↔scaled-integer round-trip doesn't drift/truncate on write. Real but
  **thin** and overlaps FINANCE/FX/PRESENTATION — carve as a small zone with
  cross-refs, never clones. Medium.

**Confirmed non-zones** (checked — do not carve): CONFIG/BOOT (only
the boot-time refusals (a pre-rename variable, an unwritable database directory) are INV-SERVING-09 and INV-INTEGRITY-08; sessions are opaque server-side
rows so there's no signing secret to fail-fast on); CONCURRENCY (no
optimistic-locking/version column exists — deliberate for a low-concurrency
household app, so nothing to catalogue); MIGRATIONS (ADR-0033 immutability is a
release/process guarantee via goose checksums, not a runtime invariant a repo
test asserts); pure infra (chi/sqlite/sqlc/vite/PWA/hosting — ADR-0013/14/15/16/18/30);
meta/process (ADR-0021/29/31/34); i18n *completeness* (a missing catalog key is
cosmetic, below the bar; error-code copy is the exception, INV-CONTRACT-05; the
privacy-safe rendering half is already PRESENTATION).
