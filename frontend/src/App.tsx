import { useEffect, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import {
  createBrowserRouter,
  Navigate,
  RouterProvider,
  useNavigate,
  type NavigateFunction,
} from "react-router";
import { useSession } from "@/hooks/useSession";
import { setCurrencyDisplay } from "@/lib/format";
import { routes } from "@/lib/routes";
import { arrivalOptions } from "@/lib/recordOnArrival";
import { DetailRoute } from "@/components/shell/DetailRoute";
import { SignInScreen } from "@/components/screens/SignInScreen";
import { OnboardingScreen } from "@/components/screens/OnboardingScreen";
import { InviteAcceptScreen } from "@/components/screens/InviteAcceptScreen";
import { ResetRequestScreen } from "@/components/screens/ResetRequestScreen";
import { ResetSetScreen } from "@/components/screens/ResetSetScreen";
import { HouseholdErasedScreen } from "@/components/screens/HouseholdErasedScreen";
import { AppShell } from "@/components/shell/AppShell";
import { RouteErrorBoundary } from "@/components/shell/RouteErrorBoundary";
import { NotFoundScreen } from "@/components/screens/NotFoundScreen";
import { DashboardScreen } from "@/components/screens/DashboardScreen";
import { AssetsHome } from "@/components/screens/AssetsHome";
import { AssetEntryScreen } from "@/components/screens/AssetEntryScreen";
import { EntryScreen } from "@/components/entry/EntryScreen";
import {
  liabilityEntryConfig,
  receivableEntryConfig,
  investmentEntryConfig,
  investmentAccruedEntryConfig,
} from "@/components/entry/groups";
import { PositionListScreen } from "@/components/positionList/PositionListScreen";
import { bankAccountDescriptor } from "@/components/positionList/descriptors/bankAccount";
import { BankAccountDetail } from "@/components/detail/BankAccountDetail";
import { propertyDescriptor } from "@/components/positionList/descriptors/property";
import { PropertyDetail } from "@/components/detail/PropertyDetail";
import { vehicleDescriptor } from "@/components/positionList/descriptors/vehicle";
import { VehicleDetail } from "@/components/detail/VehicleDetail";
import { LiabilitiesHome } from "@/components/screens/LiabilitiesHome";
import {
  liabilityPersonalDescriptor,
  liabilityInstitutionalDescriptor,
} from "@/components/positionList/descriptors/liability";
import { LiabilityDetail } from "@/components/detail/LiabilityDetail";
import { receivableDescriptor } from "@/components/positionList/descriptors/receivable";
import { ReceivableDetail } from "@/components/detail/ReceivableDetail";
import { InvestmentsHome } from "@/components/screens/InvestmentsHome";
import { stockDescriptor } from "@/components/positionList/descriptors/stock";
import { StockDetail } from "@/components/detail/StockDetail";
import { mutualFundDescriptor } from "@/components/positionList/descriptors/mutualFund";
import { MutualFundDetail } from "@/components/detail/MutualFundDetail";
import { bondDescriptor } from "@/components/positionList/descriptors/bond";
import { BondDetail } from "@/components/detail/BondDetail";
import { timeDepositDescriptor } from "@/components/positionList/descriptors/timeDeposit";
import { TimeDepositDetail } from "@/components/detail/TimeDepositDetail";
import { goldDescriptor } from "@/components/positionList/descriptors/gold";
import { GoldDetail } from "@/components/detail/GoldDetail";
import { IncomeScreen } from "@/components/screens/IncomeScreen";
import { TagsScreen } from "@/components/screens/TagsScreen";
import { SettingsScreen } from "@/components/screens/SettingsScreen";
import { SettingsFxRatesScreen } from "@/components/screens/SettingsFxRatesScreen";
import { SettingsInflationRatesScreen } from "@/components/screens/SettingsInflationRatesScreen";

// The list screens and detail pages predate the router: they take an
// `onSelect(id)` / `onBack()` callback and the entity id as a prop, with no
// router awareness. These two thin wrappers bridge that contract to the router
// so the ~20 screen/detail components stay untouched — the router lives only
// here. ListRoute hands the screen a navigate fn; DetailRoute also pulls the
// `:id` path param.
function ListRoute({ render }: { render: (nav: NavigateFunction) => ReactNode }) {
  return <>{render(useNavigate())}</>;
}

// The screens a visitor uses before they have a session, rendered by App outside
// the router. Several sign the visitor in without changing the URL, so the router
// below also claims these paths and sends a signed-in user to the dashboard.
const PRE_SESSION_PATHS: string[] = [
  routes.onboarding,
  routes.accept,
  routes.forgotPassword,
  routes.resetPassword,
  routes.erased,
];

// Every path an unauthenticated visitor is allowed to land on directly.
// Anything else (e.g. a stray /settings from a stale bookmark or a logged-out
// session) falls through to the sign-in screen — reset to dashboard so the
// address bar matches what's rendered instead of parking on an authed-only path.
const PRE_AUTH_PATHS: string[] = [routes.dashboard, ...PRE_SESSION_PATHS];

const router = createBrowserRouter([
  {
    element: <AppShell />,
    // Any error thrown while rendering a route subtree (notably a lazy chart
    // chunk that failed twice — past the lazyWithReload one-shot) surfaces here
    // instead of React Router's raw developer dump (#191).
    errorElement: <RouteErrorBoundary />,
    children: [
      { index: true, element: <DashboardScreen /> },

      // Assets
      { path: "assets", element: <AssetsHome /> },
      { path: "assets/enter", element: <AssetEntryScreen /> },
      {
        path: "assets/bank-accounts",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={bankAccountDescriptor.entityKey}
                descriptor={bankAccountDescriptor}
                onSelect={(id, opts) => nav(routes.bankAccount(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "assets/bank-accounts/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <BankAccountDetail assetId={id} onBack={() => nav(routes.bankAccounts)} />
            )}
          />
        ),
      },
      {
        path: "assets/properties",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={propertyDescriptor.entityKey}
                descriptor={propertyDescriptor}
                onSelect={(id, opts) => nav(routes.property(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "assets/properties/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <PropertyDetail assetId={id} onBack={() => nav(routes.properties)} />
            )}
          />
        ),
      },
      {
        path: "assets/vehicles",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={vehicleDescriptor.entityKey}
                descriptor={vehicleDescriptor}
                onSelect={(id, opts) => nav(routes.vehicle(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "assets/vehicles/:id",
        element: (
          <DetailRoute
            render={(id, nav) => <VehicleDetail assetId={id} onBack={() => nav(routes.vehicles)} />}
          />
        ),
      },

      // Liabilities
      { path: "liabilities", element: <LiabilitiesHome /> },
      { path: "liabilities/enter", element: <EntryScreen config={liabilityEntryConfig} /> },
      {
        path: "liabilities/personal",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={liabilityPersonalDescriptor.entityKey}
                descriptor={liabilityPersonalDescriptor}
                onSelect={(id, opts) => nav(routes.liability("personal", id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "liabilities/personal/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <LiabilityDetail liabilityId={id} onBack={() => nav(routes.liabilitiesPersonal)} />
            )}
          />
        ),
      },
      {
        path: "liabilities/institutional",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={liabilityInstitutionalDescriptor.entityKey}
                descriptor={liabilityInstitutionalDescriptor}
                onSelect={(id, opts) =>
                  nav(routes.liability("institutional", id), arrivalOptions(opts))
                }
              />
            )}
          />
        ),
      },
      {
        path: "liabilities/institutional/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <LiabilityDetail
                liabilityId={id}
                onBack={() => nav(routes.liabilitiesInstitutional)}
              />
            )}
          />
        ),
      },

      // Receivables (flat)
      { path: "receivables/enter", element: <EntryScreen config={receivableEntryConfig} /> },
      {
        path: "receivables",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={receivableDescriptor.entityKey}
                descriptor={receivableDescriptor}
                onSelect={(id, opts) => nav(routes.receivable(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "receivables/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <ReceivableDetail receivableId={id} onBack={() => nav(routes.receivables)} />
            )}
          />
        ),
      },

      // Investments
      { path: "investments", element: <InvestmentsHome /> },
      { path: "investments/enter/prices", element: <EntryScreen config={investmentEntryConfig} /> },
      {
        path: "investments/enter/accrued",
        element: <EntryScreen config={investmentAccruedEntryConfig} />,
      },
      {
        path: "investments/stocks",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={stockDescriptor.entityKey}
                descriptor={stockDescriptor}
                onSelect={(id, opts) => nav(routes.stock(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "investments/stocks/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <StockDetail investmentId={id} onBack={() => nav(routes.stocks)} />
            )}
          />
        ),
      },
      {
        path: "investments/mutual-funds",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={mutualFundDescriptor.entityKey}
                descriptor={mutualFundDescriptor}
                onSelect={(id, opts) => nav(routes.mutualFund(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "investments/mutual-funds/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <MutualFundDetail investmentId={id} onBack={() => nav(routes.mutualFunds)} />
            )}
          />
        ),
      },
      {
        path: "investments/bonds",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={bondDescriptor.entityKey}
                descriptor={bondDescriptor}
                onSelect={(id, opts) => nav(routes.bond(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "investments/bonds/:id",
        element: (
          <DetailRoute
            render={(id, nav) => <BondDetail investmentId={id} onBack={() => nav(routes.bonds)} />}
          />
        ),
      },
      {
        path: "investments/time-deposits",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={timeDepositDescriptor.entityKey}
                descriptor={timeDepositDescriptor}
                onSelect={(id, opts) => nav(routes.timeDeposit(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "investments/time-deposits/:id",
        element: (
          <DetailRoute
            render={(id, nav) => (
              <TimeDepositDetail investmentId={id} onBack={() => nav(routes.timeDeposits)} />
            )}
          />
        ),
      },
      {
        path: "investments/gold",
        element: (
          <ListRoute
            render={(nav) => (
              <PositionListScreen
                key={goldDescriptor.entityKey}
                descriptor={goldDescriptor}
                onSelect={(id, opts) => nav(routes.goldItem(id), arrivalOptions(opts))}
              />
            )}
          />
        ),
      },
      {
        path: "investments/gold/:id",
        element: (
          <DetailRoute
            render={(id, nav) => <GoldDetail investmentId={id} onBack={() => nav(routes.gold)} />}
          />
        ),
      },

      // Income (flat flow event)
      { path: "income", element: <IncomeScreen /> },

      // Tags breakdown report (flat, like Income — no detail pages).
      { path: "tags", element: <TagsScreen /> },

      { path: "settings", element: <SettingsScreen /> },
      { path: "settings/fx-rates", element: <SettingsFxRatesScreen /> },
      { path: "settings/inflation-rates", element: <SettingsInflationRatesScreen /> },

      ...PRE_SESSION_PATHS.map((path) => ({
        path,
        element: <Navigate to={routes.dashboard} replace />,
      })),

      // Unknown path → Not found screen, inside the shell.
      { path: "*", element: <NotFoundScreen /> },
    ],
  },
]);

function App() {
  const { t } = useTranslation();
  const { data: user, isPending } = useSession();
  // Set before children render so every amount on this pass uses the rule;
  // toggling multi-currency refetches the session and rerenders from here.
  setCurrencyDisplay(user?.multi_currency_enabled ? "code" : "symbol");

  useEffect(() => {
    if (isPending || user) return;
    if (!PRE_AUTH_PATHS.includes(window.location.pathname)) {
      window.history.replaceState(null, "", routes.dashboard);
    }
  }, [isPending, user]);

  if (isPending) {
    return (
      <div className="flex min-h-screen items-center justify-center text-muted-foreground">
        {t("common:loading")}
      </div>
    );
  }

  if (!user) {
    // The post-auth onboarding gate (ADR-0038) lives before the authed router:
    // its visitor holds a handshake cookie but has no session, so useSession
    // returns null. The handshake — not the URL — is the real credential; an
    // invalid one makes /onboarding/options answer 401, which OnboardingScreen
    // surfaces as a "sign in again" prompt.
    if (window.location.pathname === routes.onboarding) {
      return <OnboardingScreen />;
    }
    // Local-invite accept (ADR-0039/#281): the invitee holds only the URL token,
    // no session or handshake — the screen resolves it and sets a password.
    if (window.location.pathname === routes.accept) {
      return <InviteAcceptScreen />;
    }
    // Emailed password reset (ADR-0039/#282): the request form, and the set
    // screen where the emailed link lands with its single-use token in the URL.
    // Both are pre-session, so they live here beside the other unauth screens.
    if (window.location.pathname === routes.forgotPassword) {
      return <ResetRequestScreen />;
    }
    if (window.location.pathname === routes.resetPassword) {
      return <ResetSetScreen />;
    }
    // Post-erasure landing (ADR-0040/#300): the erase commit cleared the
    // session cookie, so this is reached the same way as the other
    // pre-session screens above — by pathname, before the sign-in fallback.
    if (window.location.pathname === routes.erased) {
      return <HouseholdErasedScreen />;
    }
    return <SignInScreen />;
  }

  return <RouterProvider router={router} />;
}

export default App;
