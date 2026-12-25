import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";

// Vite copies every variable that starts with envPrefix into the shipped
// JavaScript. Every server setting (SMTP password, OIDC client secret) starts
// with BALANCES_, so the prefix must be the narrower BALANCES_VITE_: setting it
// to BALANCES_ would publish them all (ADR-0060 R10).
// covers: INV-SERVING-10
describe("vite envPrefix", () => {
  const source = readFileSync(path.resolve(import.meta.dirname, "../../vite.config.ts"), "utf8");

  it("is BALANCES_VITE_ and nothing broader", () => {
    const m = source.match(/envPrefix:\s*(\[[^\]]*\]|"[^"]*"|'[^']*')/);
    expect(m, "vite.config.ts sets no envPrefix: Vite would default to VITE_").not.toBeNull();
    const prefixes = [...m![1].matchAll(/["']([^"']*)["']/g)].map((x) => x[1]);
    expect(prefixes).toEqual(["BALANCES_VITE_"]);
  });

  it("is what the client reads its build-time values through", () => {
    const appInfo = readFileSync(path.resolve(import.meta.dirname, "appInfo.ts"), "utf8");
    expect(appInfo).toContain("import.meta.env.BALANCES_VITE_APP_VERSION");
    expect(appInfo).not.toMatch(/import\.meta\.env\.VITE_/);
  });
});
