import logo from "../../../cmd/crabbro-web/logo.png?inline";
import type { View } from "../navigation";

export function Sprite() { return <svg class="pearl-sprite" aria-hidden="true" focusable="false" width="0" height="0">
  <defs>
    {/* Lucide (ISC). */}
    <symbol id="pearl-ico-list" viewBox="0 0 24 24" stroke-width="2">
      <line x1="8" x2="21" y1="6" y2="6"/>
      <line x1="8" x2="21" y1="12" y2="12"/>
      <line x1="8" x2="21" y1="18" y2="18"/>
      <line x1="3" x2="3.01" y1="6" y2="6"/>
      <line x1="3" x2="3.01" y1="12" y2="12"/>
      <line x1="3" x2="3.01" y1="18" y2="18"/>
    </symbol>
    <symbol id="pearl-ico-route" viewBox="0 0 24 24" stroke-width="2">
      <circle cx="6" cy="18" r="2"/>
      <path d="M9 18h7a4 4 0 0 0 0-8H8a3 3 0 0 1 0-6h7"/>
      <path d="m13 2 2 2-2 2"/>
    </symbol>
    <symbol id="pearl-ico-terminal" viewBox="0 0 24 24" stroke-width="2">
      <path d="M4 17l6-6-6-6"/>
      <path d="M12 19h8"/>
    </symbol>
    <symbol id="pearl-ico-chevron" viewBox="0 0 24 24" stroke-width="2">
      <path d="m6 9 6 6 6-6"/>
    </symbol>
    <symbol id="pearl-ico-chevron-right" viewBox="0 0 24 24" stroke-width="2">
      <path d="m9 18 6-6-6-6"/>
    </symbol>
    <symbol id="pearl-ico-server" viewBox="0 0 24 24" stroke-width="2">
      <rect width="20" height="8" x="2" y="2" rx="2" ry="2"/>
      <rect width="20" height="8" x="2" y="14" rx="2" ry="2"/>
      <line x1="6" x2="6.01" y1="6" y2="6"/>
      <line x1="6" x2="6.01" y1="18" y2="18"/>
    </symbol>
    <symbol id="pearl-ico-sliders" viewBox="0 0 24 24" stroke-width="2">
      <line x1="21" x2="14" y1="4" y2="4"/>
      <line x1="10" x2="3" y1="4" y2="4"/>
      <line x1="21" x2="12" y1="12" y2="12"/>
      <line x1="8" x2="3" y1="12" y2="12"/>
      <line x1="21" x2="16" y1="20" y2="20"/>
      <line x1="12" x2="3" y1="20" y2="20"/>
      <line x1="14" x2="14" y1="2" y2="6"/>
      <line x1="8" x2="8" y1="10" y2="14"/>
      <line x1="16" x2="16" y1="18" y2="22"/>
    </symbol>
    <symbol id="pearl-ico-chart" viewBox="0 0 24 24" stroke-width="2">
      <path d="M3 3v18h18"/>
      <path d="M8 16v-3m4 3V8m4 8v-5m4 5V6"/>
    </symbol>
    <symbol id="pearl-ico-lock" viewBox="0 0 24 24" stroke-width="2">
      <rect width="18" height="11" x="3" y="11" rx="2" ry="2"/>
      <path d="M7 11V7a5 5 0 0 1 10 0v4"/>
    </symbol>
    <symbol id="pearl-ico-replay" viewBox="0 0 24 24" stroke-width="2">
      <path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/>
      <path d="M3 3v5h5"/>
    </symbol>
    <symbol id="pearl-ico-up" viewBox="0 0 24 24" stroke-width="2">
      <path d="m5 12 7-7 7 7"/>
      <path d="M12 19V5"/>
    </symbol>
    <symbol id="pearl-ico-down" viewBox="0 0 24 24" stroke-width="2">
      <path d="M12 5v14"/>
      <path d="m19 12-7 7-7-7"/>
    </symbol>
    <symbol id="pearl-ico-play" viewBox="0 0 24 24" stroke-width="2">
      <polygon points="6 3 20 12 6 21 6 3"/>
    </symbol>
    <symbol id="pearl-ico-switch" viewBox="0 0 24 24" stroke-width="2">
      <rect width="20" height="12" x="2" y="6" rx="6"/>
      <circle cx="16" cy="12" r="2"/>
    </symbol>
    <symbol id="pearl-ico-stop" viewBox="0 0 24 24" stroke-width="2">
      <rect width="16" height="16" x="4" y="4" rx="2"/>
    </symbol>
    <symbol id="pearl-ico-undo" viewBox="0 0 24 24" stroke-width="2">
      <path d="M3 7v6h6"/>
      <path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"/>
    </symbol>
    <symbol id="pearl-ico-save" viewBox="0 0 24 24" stroke-width="2">
      <path d="M15.2 3a2 2 0 0 1 1.4.6l3.8 3.8a2 2 0 0 1 .6 1.4V19a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z"/>
      <path d="M17 21v-7a1 1 0 0 0-1-1H8a1 1 0 0 0-1 1v7"/>
      <path d="M7 3v4a1 1 0 0 0 1 1h7"/>
    </symbol>
    <symbol id="pearl-ico-trash" viewBox="0 0 24 24" stroke-width="2">
      <path d="M3 6h18"/>
      <path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/>
      <path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/>
    </symbol>
    <symbol id="pearl-ico-chat" viewBox="0 0 24 24">
      <path d="M5.2 5.6h13.6a2.3 2.3 0 0 1 2.3 2.3v6.2a2.3 2.3 0 0 1-2.3 2.3h-6.4l-4.8 3.2v-3.2H5.2A2.3 2.3 0 0 1 2.9 14V7.9a2.3 2.3 0 0 1 2.3-2.3Z"/>
      <path d="M8.2 10.3h.01M12 10.3h.01M15.8 10.3h.01" stroke-width="2.4"/>
    </symbol>
    <symbol id="pearl-ico-cart" viewBox="0 0 24 24">
      <path d="M3.2 4.6h2.2l2.1 9.7a1.6 1.6 0 0 0 1.6 1.3h7.8a1.6 1.6 0 0 0 1.55-1.2L20.2 8H6"/>
      <circle cx="9.6" cy="19.1" r="1.3"/>
      <circle cx="17" cy="19.1" r="1.3"/>
    </symbol>
    <symbol id="pearl-ico-bag" viewBox="0 0 24 24">
      <path d="M6.3 8.2h11.4l.9 10.3a1.7 1.7 0 0 1-1.7 1.9H7.1a1.7 1.7 0 0 1-1.7-1.9l.9-10.3Z"/>
      <path d="M9 8.2V6.7a3 3 0 0 1 6 0v1.5"/>
    </symbol>
    <symbol id="pearl-ico-spark" viewBox="0 0 24 24">
      <path d="M11.4 4.2c.6 4.4 2.8 6.6 7.2 7.2-4.4.6-6.6 2.8-7.2 7.2-.6-4.4-2.8-6.6-7.2-7.2 4.4-.6 6.6-2.8 7.2-7.2Z"/>
      <path d="M18.7 3.4c.2 1.2.7 1.7 1.9 1.9-1.2.2-1.7.7-1.9 1.9-.2-1.2-.7-1.7-1.9-1.9 1.2-.2 1.7-.7 1.9-1.9Z" stroke-width="1.2"/>
    </symbol>
    <symbol id="pearl-ico-layers" viewBox="0 0 24 24">
      <path d="M12 3.8 3.8 8l8.2 4.2L20.2 8 12 3.8Z"/>
      <path d="M3.8 12.2 12 16.4l8.2-4.2"/>
      <path d="M3.8 16.2 12 20.4l8.2-4.2"/>
    </symbol>
    <symbol id="pearl-ico-shield" viewBox="0 0 24 24">
      <path d="M12 3.4 5.6 5.9v5.5c0 4.2 2.6 7.5 6.4 9.2 3.8-1.7 6.4-5 6.4-9.2V5.9L12 3.4Z"/>
      <path d="m9 11.9 2.1 2.1 3.9-4"/>
    </symbol>
    <symbol id="pearl-ico-copy" viewBox="0 0 24 24">
      <rect x="8.5" y="8.5" width="11" height="11.5" rx="2.2"/>
      <path d="M15.5 8.5V6.6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v7.6a2 2 0 0 0 2 2h2.5"/>
    </symbol>
    <symbol id="pearl-ico-check" viewBox="0 0 24 24">
      <path d="m5 12.6 4.5 4.4L19 6.8"/>
    </symbol>
    <symbol id="pearl-ico-globe" viewBox="0 0 24 24" stroke-width="2">
      <circle cx="12" cy="12" r="10"/>
      <path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/>
      <path d="M2 12h20"/>
    </symbol>
  </defs>
</svg>; }
export function Crab() {
  return <img class="crab" src={logo} alt="" />;
}

const viewIcons = {
  requests: "list", gateway: "server", offload: "route", rules: "sliders", daemon: "server", settings: "lock",
};

export function ViewIcon({ view }: { view: View }) {
  return <Icon name={viewIcons[view]} />;
}

export function Icon({ name, class: className }: { name: string; class?: string }) {
  return (
    <svg class={className ? `ico ${className}` : "ico"} viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
      <use href={`#pearl-ico-${name}`} />
    </svg>
  );
}

export function SelectChevron({ class: className }: { class?: string }) {
  return <Icon name="chevron" class={className} />;
}
