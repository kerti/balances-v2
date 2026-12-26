import { afterEach, beforeEach, it, expect, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { Outlet } from "react-router";
import { screen } from "@testing-library/react";
import { server } from "@/test/server";
import { renderWithProviders } from "@/test/renderWithProviders";

// The shell pulls in sidebar queries unrelated to routing; stub it to a bare
// outlet so the real route table is what's under test.
vi.mock("@/components/shell/AppShell", () => ({ AppShell: () => <Outlet /> }));
vi.mock("@/components/screens/DashboardScreen", () => ({
  DashboardScreen: () => <div data-testid="dashboard-stub" />,
}));

// createBrowserRouter reads the location when App's module loads, so each test
// needs its own copy of the module.
beforeEach(() => vi.resetModules());
afterEach(() => window.history.replaceState(null, "", "/"));

it("renders the Not found screen, with a dashboard link, for an unknown path", async () => {
  window.history.pushState(null, "", "/does-not-exist");
  server.use(
    http.get("/api/me", () =>
      HttpResponse.json({ id: "u1", household_id: "hh-1", display_name: "Pat", locale: "en-GB" }),
    ),
  );
  const { default: App } = await import("@/App");
  renderWithProviders(<App />);

  expect(await screen.findByTestId("not-found-screen")).toBeInTheDocument();
  expect(screen.getByTestId("not-found-dashboard-link")).toHaveAttribute("href", "/");
  expect(window.location.pathname).toBe("/does-not-exist");
});

// covers: INV-PRESENTATION-41
// #1100: these screens sign the visitor in without leaving their own URL, so the
// signed-in router has to know the paths or it renders Not found over a success.
it.each(["/onboarding", "/accept?token=t", "/reset?token=t", "/forgot-password", "/erased"])(
  "sends a signed-in user from %s to the dashboard",
  async (path) => {
    window.history.pushState(null, "", path);
    server.use(
      http.get("/api/me", () =>
        HttpResponse.json({ id: "u1", household_id: "hh-1", display_name: "Pat", locale: "en-GB" }),
      ),
    );
    const { default: App } = await import("@/App");
    renderWithProviders(<App />);

    expect(await screen.findByTestId("dashboard-stub")).toBeInTheDocument();
    expect(window.location.pathname + window.location.search).toBe("/");
  },
);
