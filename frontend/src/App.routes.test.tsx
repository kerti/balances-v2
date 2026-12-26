import { it, expect, vi } from "vitest";
import { matchRoutes, type RouteObject } from "react-router";
import { routes } from "@/lib/routes";

const captured = vi.hoisted(() => ({ table: [] as unknown[] }));
vi.mock("react-router", async (importActual) => {
  const actual = await importActual<typeof import("react-router")>();
  return {
    ...actual,
    createBrowserRouter: (table: RouteObject[]) => {
      captured.table = table;
      return actual.createBrowserRouter(table);
    },
  };
});

// covers: INV-PRESENTATION-41
// Every link, redirect and back button takes its address from `routes`, so an
// entry the signed-in route table does not know is a way to land on Not found
// (#1100). `routes` drives the list: a new entry is checked without editing this.
const addresses = [
  ...Object.values(routes).map((route) =>
    // Builders take an id, except liability(subtype, id); any string fits an id.
    typeof route === "string" ? route : route("personal", "some-id"),
  ),
  routes.liability("institutional", "some-id"),
];

it("knows every address the app can send a signed-in user to", async () => {
  await import("@/App");
  const table = captured.table as RouteObject[];
  const landsOnNotFound = (address: string) =>
    (matchRoutes(table, address)?.at(-1)?.route.path ?? (address === "/" ? "" : "*")) === "*";

  expect(landsOnNotFound("/does-not-exist")).toBe(true);
  expect(addresses.filter(landsOnNotFound)).toEqual([]);
});
