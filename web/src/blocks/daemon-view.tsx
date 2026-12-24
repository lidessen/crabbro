import { mapSignal, signal } from "meowjsx/signal";
import { snapshot, type Snapshot } from "../data";
import { refreshSnapshot } from "../snapshot-store";
import { Icon, ViewIcon } from "./workbench-icons";
import "./operations.css";

type DiagnosticState = "active" | "off" | "unknown" | "disconnected";
type CopyKey = "proxy" | "gateway" | "uds";

interface CopyFeedback {
  key: CopyKey;
  status: "copied" | "fallback";
  message: string;
}

interface ParsedDaemonStatus {
  version?: string;
  pid?: number;
  executable?: string;
  uptimeSeconds?: number;
  proxyAddr?: string;
  gatewayAddr?: string;
  gatewayEnabled?: boolean;
  requestCount?: number;
  ruleCount?: number;
  mitmEnabled?: boolean;
  mitmCertInstalled?: boolean;
}

const feedback = signal("");
const busy = signal(false);
const copyFeedback = signal<CopyFeedback | null>(null);
let activeOp = 0;
let copyTimer: ReturnType<typeof setTimeout> | undefined;
let copyRevision = 0;

function clearCopyTimer() {
  if (copyTimer !== undefined) {
    clearTimeout(copyTimer);
    copyTimer = undefined;
  }
}

export function resetDaemonViewState() {
  activeOp += 1;
  feedback.value = "";
  busy.value = false;
  copyFeedback.value = null;
  copyRevision++;
  clearCopyTimer();
}

function nonEmptyString(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return trimmed ? trimmed : undefined;
}

function nonNegativeInt(value: unknown): number | undefined {
  if (typeof value !== "number" || !Number.isFinite(value) || value < 0) return undefined;
  return Math.floor(value);
}

function positiveInt(value: unknown): number | undefined {
  if (typeof value !== "number" || !Number.isInteger(value) || value <= 0) return undefined;
  return value;
}

function optionalBool(value: unknown): boolean | undefined {
  return typeof value === "boolean" ? value : undefined;
}

function parseDaemonStatus(data: Snapshot): ParsedDaemonStatus {
  if (!data.connected || !data.status || typeof data.status !== "object") {
    return {};
  }
  const raw = data.status;
  return {
    version: nonEmptyString(raw.version),
    pid: positiveInt(raw.pid),
    executable: nonEmptyString(raw.executable),
    uptimeSeconds: nonNegativeInt(raw.uptimeSeconds),
    proxyAddr: nonEmptyString(raw.proxyAddr),
    gatewayAddr: nonEmptyString(raw.gatewayAddr),
    gatewayEnabled: optionalBool(raw.gatewayEnabled),
    requestCount: nonNegativeInt(raw.requestCount),
    ruleCount: nonNegativeInt(raw.ruleCount),
    mitmEnabled: optionalBool(raw.mitmEnabled),
    mitmCertInstalled: optionalBool(raw.mitmCertInstalled),
  };
}

export function formatUptime(seconds: number): string {
  const total = Math.max(0, Math.floor(seconds));
  if (total < 60) return `${total}s`;
  const minutes = Math.floor(total / 60);
  const remSeconds = total % 60;
  if (minutes < 60) return remSeconds > 0 ? `${minutes}m ${remSeconds}s` : `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  const remMinutes = minutes % 60;
  if (hours < 24) return remMinutes > 0 ? `${hours}h ${remMinutes}m` : `${hours}h`;
  const days = Math.floor(hours / 24);
  const remHours = hours % 24;
  return remHours > 0 ? `${days}d ${remHours}h` : `${days}d`;
}

function legacyCopy(text: string): boolean {
  if (typeof document === "undefined" || typeof document.execCommand !== "function") return false;
  const area = document.createElement("textarea");
  area.value = text;
  area.setAttribute("readonly", "");
  area.setAttribute("aria-hidden", "true");
  area.style.position = "fixed";
  area.style.top = "0";
  area.style.left = "-9999px";
  area.style.opacity = "0";
  document.body.appendChild(area);
  let copied = false;
  try {
    area.focus();
    area.select();
    area.setSelectionRange(0, area.value.length);
    copied = document.execCommand("copy");
  } catch {
    copied = false;
  }
  area.remove();
  return copied;
}

function selectTargetText(elementId: string) {
  if (typeof document === "undefined" || typeof window === "undefined") return;
  const el = document.getElementById(elementId);
  if (!el || typeof document.createRange !== "function") return;
  try {
    const range = document.createRange();
    range.selectNodeContents(el);
    const selection = window.getSelection();
    selection?.removeAllRanges();
    selection?.addRange(range);
  } catch {
    // Best-effort selection fallback when clipboard access is unavailable.
  }
}

async function copyAddress(key: CopyKey, value: string, elementId: string) {
  const rev = ++copyRevision;
  clearCopyTimer();
  let ok = false;
  try {
    if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      await navigator.clipboard.writeText(value);
      ok = true;
    }
  } catch {
    ok = false;
  }
  if (!ok) ok = legacyCopy(value);
  if (rev !== copyRevision) return;
  if (!ok) selectTargetText(elementId);

  if (ok) {
    copyFeedback.value = { key, status: "copied", message: `Copied ${value} to clipboard.` };
    copyTimer = setTimeout(() => {
      if (rev === copyRevision) copyFeedback.value = null;
    }, 1800);
  } else {
    copyFeedback.value = { key, status: "fallback", message: "Clipboard unavailable — select and copy manually." };
    copyTimer = setTimeout(() => {
      if (rev === copyRevision) copyFeedback.value = null;
    }, 3200);
  }
}

async function refreshDaemon() {
  if (busy.value) return;
  const op = ++activeOp;
  busy.value = true;
  feedback.value = "";
  try {
    const result = await refreshSnapshot();
    if (op === activeOp && result.status === "error") {
      feedback.value = "Could not refresh daemon status.";
    }
  } catch {
    if (op === activeOp) {
      feedback.value = "Could not refresh daemon status.";
    }
  } finally {
    if (op === activeOp) busy.value = false;
  }
}

function StatusBadge({ state, label }: { state: DiagnosticState; label: string }) {
  return <span class="ops-daemon-badge" data-state={state}>{label}</span>;
}

function CopyButton({ copyKey, value, elementId, label }: {
  copyKey: CopyKey;
  value: string;
  elementId: string;
  label: string;
}) {
  return mapSignal(copyFeedback, current => {
    const isCurrent = current?.key === copyKey;
    const copied = isCurrent && current.status === "copied";
    return <button
      type="button"
      class="ops-button ops-daemon-copy"
      aria-label={label}
      data-copied={copied ? "true" : undefined}
      onClick={() => copyAddress(copyKey, value, elementId)}
    >
      <Icon name={copied ? "check" : "copy"}/>
      {copied ? "Copied" : "Copy"}
    </button>;
  });
}

export function DaemonView() {
  return <section class="ops-page ops-daemon" aria-label="Daemon">
    <header class="ops-header">
      <div class="ops-heading">
        <h1 class="ops-title"><ViewIcon view="daemon"/>Daemon</h1>
        <p class="ops-subtitle">Connection health, service endpoints, and runtime diagnostics.</p>
      </div>
      <div class="ops-actions">
        {mapSignal(busy, pending => <button type="button" class="ops-button" disabled={pending} onClick={() => refreshDaemon()}>
          <Icon name="replay"/>Refresh
        </button>)}
      </div>
    </header>
    {mapSignal(feedback, message => message && <p class="ops-message ops-error" role="alert">{message}</p>)}
    {mapSignal(snapshot, data => {
      const connected = Boolean(data.connected);
      const status = parseDaemonStatus(data);
      const udsPath = nonEmptyString(data.udsPath);
      const snapshotError = nonEmptyString(data.error);

      const proxyState: { state: DiagnosticState; label: string } = !connected
        ? { state: "disconnected", label: "Disconnected" }
        : status.proxyAddr
          ? { state: "active", label: "Active" }
          : { state: "unknown", label: "Unknown" };

      const mitmState: { state: DiagnosticState; label: string } = !connected || status.mitmEnabled === undefined
        ? { state: "unknown", label: "Unknown" }
        : status.mitmEnabled
          ? { state: "active", label: "Enabled" }
          : { state: "off", label: "Disabled" };

      const certState: { state: DiagnosticState; label: string } = !connected || status.mitmCertInstalled === undefined
        ? { state: "unknown", label: "Unknown" }
        : status.mitmCertInstalled
          ? { state: "active", label: "Trusted" }
          : { state: "off", label: "Not installed" };

      const gatewayState: { state: DiagnosticState; label: string } = !connected
        ? { state: "disconnected", label: "Disconnected" }
        : status.gatewayEnabled === undefined
          ? { state: "unknown", label: "Unknown" }
          : status.gatewayEnabled
            ? { state: "active", label: "Active" }
            : { state: "off", label: "Disabled" };

      const hasRuntimeMeta = connected && (
        status.pid !== undefined ||
        status.requestCount !== undefined ||
        status.ruleCount !== undefined ||
        status.executable !== undefined
      );

      return <>
        <dl class="ops-daemon-summary" aria-label="Daemon status summary">
          <div class="ops-daemon-stat">
            <dt>Connection</dt>
            <dd>
              <StatusBadge
                state={connected ? "active" : "disconnected"}
                label={connected ? "Connected" : "Disconnected"}
              />
            </dd>
          </div>
          <div class="ops-daemon-stat">
            <dt>Uptime</dt>
            <dd class={status.uptimeSeconds !== undefined ? "ops-daemon-stat-mono" : "ops-daemon-muted"}>
              {status.uptimeSeconds !== undefined ? formatUptime(status.uptimeSeconds) : "Unknown"}
            </dd>
          </div>
          <div class="ops-daemon-stat">
            <dt>Version</dt>
            <dd class={status.version ? "ops-daemon-stat-mono" : "ops-daemon-muted"}>
              {status.version ?? "Unknown"}
            </dd>
          </div>
        </dl>

        {!connected && (
          <p class={snapshotError ? "ops-daemon-banner is-error" : "ops-daemon-banner"} role={snapshotError ? "alert" : "status"}>
            {snapshotError ? `Offline · ${snapshotError}` : "Offline · Connect to crabbrod to inspect live daemon status."}
          </p>
        )}
        {connected && snapshotError && (
          <p class="ops-daemon-banner is-error" role="alert">Partial status · {snapshotError}</p>
        )}

        <div class="ops-daemon-body">
          <div class="ops-daemon-grid">
            <section class="ops-daemon-panel" aria-label="Proxy">
              <div class="ops-daemon-panel-head">
                <h2 class="ops-daemon-panel-title"><Icon name="shield"/>Proxy</h2>
                <StatusBadge state={proxyState.state} label={proxyState.label}/>
              </div>
              <dl class="ops-daemon-facts">
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Listen address</dt>
                  <dd class="ops-daemon-value">
                    {status.proxyAddr ? <>
                      <code id="ops-daemon-addr-proxy" class="ops-daemon-code">{status.proxyAddr}</code>
                      <CopyButton
                        copyKey="proxy"
                        value={status.proxyAddr}
                        elementId="ops-daemon-addr-proxy"
                        label="Copy proxy listen address"
                      />
                    </> : <span class="ops-daemon-muted">{connected ? "Not reported" : "Unavailable"}</span>}
                  </dd>
                </div>
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">HTTPS interception (MITM)</dt>
                  <dd class="ops-daemon-value">
                    <StatusBadge state={mitmState.state} label={mitmState.label}/>
                  </dd>
                </div>
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Certificate (CA)</dt>
                  <dd class="ops-daemon-value">
                    <StatusBadge state={certState.state} label={certState.label}/>
                  </dd>
                </div>
              </dl>
            </section>

            <section class="ops-daemon-panel" aria-label="Gateway">
              <div class="ops-daemon-panel-head">
                <h2 class="ops-daemon-panel-title"><Icon name="server"/>Gateway</h2>
                <StatusBadge state={gatewayState.state} label={gatewayState.label}/>
              </div>
              <dl class="ops-daemon-facts">
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Listen address</dt>
                  <dd class="ops-daemon-value">
                    {status.gatewayEnabled && status.gatewayAddr ? <>
                      <code id="ops-daemon-addr-gateway" class="ops-daemon-code">{status.gatewayAddr}</code>
                      <CopyButton
                        copyKey="gateway"
                        value={status.gatewayAddr}
                        elementId="ops-daemon-addr-gateway"
                        label="Copy gateway listen address"
                      />
                    </> : <span class="ops-daemon-muted">
                      {!connected
                        ? "Unavailable"
                        : status.gatewayEnabled === false
                          ? "Not listening"
                          : status.gatewayEnabled === undefined
                            ? "Unknown"
                            : "Not reported"}
                    </span>}
                  </dd>
                </div>
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Service status</dt>
                  <dd class="ops-daemon-value">
                    <StatusBadge state={gatewayState.state} label={gatewayState.label}/>
                  </dd>
                </div>
              </dl>
            </section>
          </div>

          <section class="ops-daemon-panel ops-daemon-runtime" aria-label="Control & runtime">
            <div class="ops-daemon-panel-head">
              <h2 class="ops-daemon-panel-title"><Icon name="terminal"/>Control &amp; runtime</h2>
            </div>
            <dl class="ops-daemon-facts">
              <div class="ops-daemon-row">
                <dt class="ops-daemon-label">Control socket</dt>
                <dd class="ops-daemon-value">
                  {udsPath ? <>
                    <code id="ops-daemon-addr-uds" class="ops-daemon-code">{udsPath}</code>
                    <CopyButton
                      copyKey="uds"
                      value={udsPath}
                      elementId="ops-daemon-addr-uds"
                      label="Copy control socket path"
                    />
                  </> : <span class="ops-daemon-muted">Unavailable</span>}
                </dd>
              </div>
              {hasRuntimeMeta && status.pid !== undefined && (
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Process ID</dt>
                  <dd class="ops-daemon-value"><code class="ops-daemon-code">{String(status.pid)}</code></dd>
                </div>
              )}
              {hasRuntimeMeta && status.requestCount !== undefined && (
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Captured requests</dt>
                  <dd class="ops-daemon-value"><code class="ops-daemon-code">{status.requestCount.toLocaleString()}</code></dd>
                </div>
              )}
              {hasRuntimeMeta && status.ruleCount !== undefined && (
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Loaded rules</dt>
                  <dd class="ops-daemon-value"><code class="ops-daemon-code">{status.ruleCount.toLocaleString()}</code></dd>
                </div>
              )}
              {hasRuntimeMeta && status.executable && (
                <div class="ops-daemon-row">
                  <dt class="ops-daemon-label">Executable</dt>
                  <dd class="ops-daemon-value"><code class="ops-daemon-code">{status.executable}</code></dd>
                </div>
              )}
            </dl>
          </section>

          {mapSignal(copyFeedback, current => current && (
            <p class={current.status === "fallback" ? "ops-daemon-note is-fallback" : "ops-daemon-note"} role="status">
              {current.message}
            </p>
          ))}
        </div>
      </>;
    })}
  </section>;
}
