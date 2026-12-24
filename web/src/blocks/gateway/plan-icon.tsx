import type { PlanView } from "../../gateway-contract";
import { PLAN_ICON_GLYPHS } from "./plan-icon-paths";
import { resolvePlanProvider, type PlanProviderId } from "./plan-provider";

export { PLAN_PROVIDERS, matchEndpointHost, matchPlanIdFallback, matchProviderId, parseEndpointHost, resolvePlanProvider } from "./plan-provider";
export type { PlanProviderId, PlanProviderMeta, ResolvePlanProviderInput } from "./plan-provider";

export interface PlanIconProps {
  /** Full or partial plan object; authoritative `provider` metadata and endpoint checks run before ID fallback. */
  plan?: Pick<PlanView, "id" | "provider" | "endpoints">;
  /** Fallback plan identifier used only when `plan` is omitted or has no endpoints. */
  id?: string;
  /** Rendered icon width and height in CSS pixels. Defaults to 16. */
  size?: number;
  /** Optional additional class name(s). */
  className?: string;
  /** Optional accessible title; when omitted, the icon is rendered decorative (`aria-hidden="true"`). */
  title?: string;
}

const iconStyle = {
  display: "inline-block",
  flex: "none",
  verticalAlign: "-0.18em",
};

function mergeClasses(...values: (string | undefined)[]): string {
  return values.filter(Boolean).join(" ");
}

/**
 * Offline, monochrome provider brand icon for Crabbro Gateway plans.
 *
 * - Renders inline SVG using `currentColor` with no badge/plate background so
 *   icons stay legible across both light and dark themes.
 * - Makes zero network calls and references no external URLs.
 * - Resolves via authoritative `provider` metadata first, then exact official
 *   endpoint host, and falls back to conservative plan ID matching only when
 *   provider metadata is omitted and endpoints are absent or protocol-only.
 * - Covers every built-in `PlanProviderId` with a dedicated brand glyph and
 *   falls back to Crabbro's neutral gateway icon (`#pearl-ico-server`) for
 *   unrecognized, custom, spoofed, or conflicting plans.
 */
export function PlanIcon({ plan, id, size = 16, className, title }: PlanIconProps) {
  const provider: PlanProviderId | null = resolvePlanProvider({ plan, id });
  const glyph = provider ? PLAN_ICON_GLYPHS[provider] : undefined;
  const dim = String(size);
  const label = title?.trim() || undefined;
  const decorative = !label;

  if (!provider || !glyph) {
    return (
      <svg
        class={mergeClasses("gw-plan-icon", "is-fallback", className)}
        data-provider={provider ?? "unknown"}
        width={dim}
        height={dim}
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        stroke-width="1.75"
        stroke-linecap="round"
        stroke-linejoin="round"
        style={iconStyle}
        role={decorative ? undefined : "img"}
        aria-label={label}
        aria-hidden={decorative ? "true" : undefined}
        focusable="false"
      >
        {label ? <title>{label}</title> : null}
        <use href="#pearl-ico-server" />
      </svg>
    );
  }

  return (
    <svg
      class={mergeClasses("gw-plan-icon", `is-${provider}`, className)}
      data-provider={provider}
      width={dim}
      height={dim}
      viewBox={glyph.viewBox}
      fill="currentColor"
      fill-rule={glyph.fillRule}
      style={iconStyle}
      role={decorative ? undefined : "img"}
      aria-label={label}
      aria-hidden={decorative ? "true" : undefined}
      focusable="false"
    >
      {label ? <title>{label}</title> : null}
      {glyph.paths.map((path, index) => (
        <path
          key={index}
          d={path.d}
          fill-rule={path.fillRule}
          clip-rule={path.clipRule}
          transform={path.transform}
        />
      ))}
    </svg>
  );
}
