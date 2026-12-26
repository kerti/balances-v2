import type { ChangeEvent } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Globe } from "lucide-react";
import { AppLogo } from "@/components/shell/AppLogo";
import { AuthLayout } from "@/components/shell/AuthLayout";
import { AppInfo } from "@/components/shell/AppInfo";
import { LocalAuthForm } from "@/components/common/LocalAuthForm";
import { useAuthMethods } from "@/hooks/useAuthMethods";
import { useIsMobile } from "@/hooks/use-mobile";
import { useLocale } from "@/i18n/useLocale";
import { SUPPORTED_LOCALES, type Locale } from "@/i18n";
import { Card, CardContent, CardDescription, CardFooter, CardHeader } from "@/components/ui/card";
import { Select } from "@/components/ui/select";

// In-language display names, shown regardless of the active UI language so a
// visitor reading the wrong language can still find their option. Mirrors the
// Settings LanguageCard map; kept local so the two screens stay independent.
const LANGUAGE_LABELS: Record<Locale, string> = {
  "en-GB": "English",
  "id-ID": "Bahasa Indonesia",
};

export function SignInScreen() {
  const { t } = useTranslation("common");
  // Pre-auth picker is display-only (ADR-0035): switching the language updates
  // i18next + localStorage for the unauthenticated UI and is carried to the
  // backend via the start link's ?lng= so a brand-new account is seeded in the
  // chosen language. It never PATCHes an account — a returning user's saved
  // locale always wins after sign-in. The initial value is navigator-derived by
  // i18next's language detector, so the picker arrives pre-filled.
  const { locale, setLocale } = useLocale();

  // Which identity providers this instance offers (ADR-0039). Until it resolves
  // we render no provider affordance; on a fetch failure we fall back to showing
  // Google so a transient blip never strands a hosted user at a blank door.
  const { data: methods, isError: methodsError } = useAuthMethods();
  const showGoogle = methods ? methods.google : methodsError;
  const showLocal = methods ? methods.local : false;

  const onChange = (e: ChangeEvent<HTMLSelectElement>) => {
    void setLocale(e.target.value as Locale);
  };

  const isMobile = useIsMobile();

  // Public-demo notice (ADR-0041, #346/CF-03): the demo is a shared, public,
  // writable sandbox behind one login, so state the terms up front — shared
  // account, no real data, gone within the hour, no warranty, and the maintainer-run
  // out-of-cycle reset (requested via the project link in the footer).
  // `restore-commit` stays live on demo (accept + document, ADR-0041) — this
  // notice is the documented acceptance of the defacement-until-reset window.
  //
  // Placement is by breakpoint (ADR-0050 amendment): on desktop it rides
  // AuthLayout's `aside` slot for room to breathe beside the hero; on phones it
  // sits in the Card's flow where it belongs. `useIsMobile` mounts exactly one
  // of the two, so the `signin-demo-notice` testid is never duplicated.
  const demoNotice = methods?.demo_mode ? (
    <div
      data-testid="signin-demo-notice"
      role="note"
      className="space-y-2 rounded-lg border border-border bg-muted/50 p-3 text-xs text-muted-foreground md:bg-background/60 md:p-4 md:text-sm"
    >
      <p className="font-medium text-foreground">{t("signIn.demoNotice.title")}</p>
      <ul className="list-disc space-y-1 pl-4">
        <li>{t("signIn.demoNotice.shared")}</li>
        <li>{t("signIn.demoNotice.noReal")}</li>
        <li>{t("signIn.demoNotice.wipe")}</li>
        <li>{t("signIn.demoNotice.warranty")}</li>
        <li>{t("signIn.demoNotice.reset")}</li>
      </ul>
    </div>
  ) : undefined;

  return (
    <AuthLayout aside={isMobile ? undefined : demoNotice}>
      <Card className="w-full max-w-md">
        {/* Compact corner control (#842): globe + current language + chevron. A
            native select under the hood, so the platform picker still opens on a
            phone; the visible label is the selected option's in-language name. */}
        <div className="flex justify-end px-4">
          <Label htmlFor="signin-language" className="sr-only">
            {t("signIn.languageLabel")}
          </Label>
          <div className="relative">
            <Globe
              aria-hidden
              className="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground md:left-2 md:size-3.5"
            />
            <Select
              id="signin-language"
              data-testid="signin-language-select"
              value={locale}
              onChange={onChange}
              className="w-auto field-sizing-content pl-8 md:h-7 md:border-transparent md:pl-7 md:text-xs md:shadow-none md:hover:bg-muted"
            >
              {SUPPORTED_LOCALES.map((l) => (
                <option key={l} value={l}>
                  {LANGUAGE_LABELS[l]}
                </option>
              ))}
            </Select>
          </div>
        </div>
        <CardHeader>
          <AppLogo className="w-full h-auto md:hidden" />
          {/* Redundant with the desktop hero tagline, so mobile-only. */}
          <CardDescription className="md:hidden">{t("signIn.tagline")}</CardDescription>
        </CardHeader>
        <CardContent className="space-y-4">
          {isMobile && demoNotice}
          {showGoogle && (
            <Button asChild variant="outline" className="w-full">
              <a
                href={`/api/auth/google/start?lng=${encodeURIComponent(locale)}`}
                data-testid="signin-google"
              >
                {t("signIn.withGoogle")}
              </a>
            </Button>
          )}

          {showGoogle && showLocal && (
            <div className="flex items-center gap-2" data-testid="signin-divider">
              <div className="h-px flex-1 bg-border" />
              <span className="text-xs uppercase text-muted-foreground">{t("signIn.or")}</span>
              <div className="h-px flex-1 bg-border" />
            </div>
          )}

          {showLocal && <LocalAuthForm />}
        </CardContent>
        {/* Same identity block as the sidebar footer (issue #123) so an
            unauthenticated visitor can still see the version, deploy target,
            and project/maintainer links. */}
        <CardFooter className="border-t pt-4">
          <AppInfo variant="split" />
        </CardFooter>
      </Card>
    </AuthLayout>
  );
}
