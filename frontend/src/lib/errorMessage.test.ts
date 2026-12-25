import { describe, it, expect } from "vitest";

import i18n from "@/i18n";
import { ApiError } from "@/api/client";
import { errorMessage } from "@/lib/errorMessage";
import enErrors from "@/locales/en/errors.json";
import idErrors from "@/locales/id/errors.json";
import backupDecimalFields from "@/lib/backupDecimalFields.json";
import backupRequiredFields from "@/lib/backupRequiredFields.json";

// Assertions read the live catalog via i18n.t(...) rather than hardcoding
// English copy, so a copy edit in errors.json doesn't break these tests — the
// behaviour under test is the envelope→key resolution, not the wording.

describe("errorMessage", () => {
  it("resolves an envelope code to its catalog string", () => {
    const err = new ApiError(404, "not found", { code: "NOT_FOUND" });
    expect(errorMessage(err)).toBe(i18n.t("errors:code.NOT_FOUND"));
  });

  it("interpolates envelope args into the template", () => {
    const err = new ApiError(400, "bad id", {
      code: "INVALID_ID",
      args: { field: "asset_id" },
    });
    expect(errorMessage(err)).toBe(i18n.t("errors:code.INVALID_ID", { field: "asset_id" }));
  });

  it("resolves a known VALIDATION rule sub-key into the outer template", () => {
    const err = new ApiError(400, "validation", {
      code: "VALIDATION",
      args: { field: "email", rule: "email" },
    });
    const rule = i18n.t("errors:code.VALIDATION_RULE.email");
    expect(errorMessage(err)).toBe(i18n.t("errors:code.VALIDATION", { field: "email", rule }));
  });

  it("falls back to the raw rule token for an unknown VALIDATION rule", () => {
    const err = new ApiError(400, "validation", {
      code: "VALIDATION",
      args: { field: "amount", rule: "mystery_rule" },
    });
    expect(errorMessage(err)).toBe(
      i18n.t("errors:code.VALIDATION", {
        field: "amount",
        rule: "mystery_rule",
      }),
    );
  });

  it("maps an unknown envelope code to the generic UNKNOWN copy", () => {
    const err = new ApiError(500, "weird", { code: "TOTALLY_FAKE_CODE" });
    expect(errorMessage(err)).toBe(i18n.t("errors:code.UNKNOWN"));
  });

  it("returns UNKNOWN for an ApiError whose body is a raw string", () => {
    const err = new ApiError(500, "oops", "plain text body");
    expect(errorMessage(err)).toBe(i18n.t("errors:code.UNKNOWN"));
  });

  it("returns UNKNOWN for an ApiError with no body", () => {
    const err = new ApiError(500, "oops");
    expect(errorMessage(err)).toBe(i18n.t("errors:code.UNKNOWN"));
  });

  it("surfaces a native Error message verbatim", () => {
    expect(errorMessage(new Error("network down"))).toBe("network down");
  });

  it("uses the fallback arg for a non-Error throw when given one", () => {
    expect(errorMessage("a thrown string", "custom fallback")).toBe("custom fallback");
  });

  it("falls back to UNKNOWN for a non-Error throw with no fallback", () => {
    expect(errorMessage({ weird: true })).toBe(i18n.t("errors:code.UNKNOWN"));
  });
});

// A refused Restore names where, in the backend's own ids (ADR-0060 R1). The
// message shows readable labels, picks its template by `reason`, and never
// carries the figure. The pair list is shared with the backend, whose test fails
// until it matches the sections and columns a Restore can refuse.
describe("BACKUP_VALUE_OUT_OF_RANGE", () => {
  const refused = (reason: string, section: string, field: string, row = 3) =>
    new ApiError(422, "refused", {
      code: "BACKUP_VALUE_OUT_OF_RANGE",
      args: { section, row, field, reason },
    });

  // covers: INV-BACKUP-17
  it("has an en and id label for every section and field a Restore can name", () => {
    expect(backupDecimalFields.length).toBeGreaterThan(0);
    for (const errors of [enErrors, idErrors]) {
      const { BACKUP_SECTION, BACKUP_FIELD } = errors.code as unknown as {
        BACKUP_SECTION: Record<string, string>;
        BACKUP_FIELD: Record<string, string>;
      };
      for (const { section, field } of backupDecimalFields) {
        expect(BACKUP_SECTION[section], `section label ${section}`).toBeTruthy();
        expect(BACKUP_FIELD[field], `field label ${field}`).toBeTruthy();
      }
    }
  });

  // covers: INV-BACKUP-17
  it("renders a range refusal with readable labels", async () => {
    await i18n.changeLanguage("en-GB");
    expect(errorMessage(refused("range", "asset_snapshots", "amount"))).toBe(
      "This backup can't be restored. In Asset snapshots, row 3, the Amount is too large or too small for Balances to store. Nothing was changed. In the household this backup came from, change that figure to a smaller one, download a new backup, and restore that one.",
    );
  });

  // covers: INV-BACKUP-17
  it("renders a scale refusal with readable labels, in the active locale", async () => {
    await i18n.changeLanguage("en-GB");
    try {
      expect(errorMessage(refused("scale", "investment_snapshots", "price_per_unit", 12))).toBe(
        "This backup can't be restored. In Investment snapshots, row 12, the Price per unit has more decimal places than Balances can store. Nothing was changed. In the household this backup came from, round that figure, download a new backup, and restore that one.",
      );
      await i18n.changeLanguage("id-ID");
      expect(errorMessage(refused("scale", "investment_snapshots", "price_per_unit", 12))).toBe(
        "Cadangan ini tidak dapat dipulihkan. Pada Snapshot investasi, baris 12, angka Harga per unit memiliki lebih banyak angka desimal daripada yang dapat disimpan Balances. Tidak ada yang diubah. Di rumah tangga asal cadangan ini, bulatkan angka itu, unduh cadangan baru, lalu pulihkan yang baru.",
      );
    } finally {
      await i18n.changeLanguage("en-GB");
    }
  });

  it("falls back to the raw id for a section or field with no label", async () => {
    await i18n.changeLanguage("en-GB");
    expect(errorMessage(refused("range", "future_section", "future_field", 1))).toContain(
      "In future_section, row 1, the future_field is",
    );
  });
});

// A refused Restore can also name a row that left a key out (BACKUP_FIELD_MISSING),
// with the same section and field ids. Every pair the backend can name has a label.
describe("BACKUP_FIELD_MISSING", () => {
  const missing = (section: string, field: string, row = 2) =>
    new ApiError(422, "refused", {
      code: "BACKUP_FIELD_MISSING",
      args: { section, row, field },
    });

  // covers: INV-BACKUP-20
  it("has an en and id label for every section and field a Restore can name as missing", () => {
    expect(backupRequiredFields.length).toBeGreaterThan(0);
    for (const errors of [enErrors, idErrors]) {
      const { BACKUP_SECTION, BACKUP_FIELD } = errors.code as unknown as {
        BACKUP_SECTION: Record<string, string>;
        BACKUP_FIELD: Record<string, string>;
      };
      for (const { section, field } of backupRequiredFields) {
        expect(BACKUP_SECTION[section], `section label ${section}`).toBeTruthy();
        expect(BACKUP_FIELD[field], `field label ${field}`).toBeTruthy();
      }
    }
  });

  // covers: INV-BACKUP-20
  it("renders readable labels, in the active locale", async () => {
    await i18n.changeLanguage("en-GB");
    try {
      expect(errorMessage(missing("asset_snapshots", "amount"))).toBe(
        "This backup can't be restored. In Asset snapshots, row 2, the Amount is missing. Nothing was changed. The file may have been edited or damaged. Download a new backup from the household it came from, and restore that one.",
      );
      await i18n.changeLanguage("id-ID");
      expect(errorMessage(missing("assets", "native_currency"))).toBe(
        "Cadangan ini tidak dapat dipulihkan. Pada Aset, baris 2, Mata uang tidak ada. Tidak ada yang diubah. Berkas ini mungkin telah diubah atau rusak. Unduh cadangan baru dari rumah tangga asal, lalu pulihkan cadangan itu.",
      );
    } finally {
      await i18n.changeLanguage("en-GB");
    }
  });
});
