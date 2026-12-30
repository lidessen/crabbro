import { signal } from "meowjsx/signal";
import { loadSnapshot } from "./bridge";
import { snapshot, type Snapshot } from "./data";

export type RefreshSnapshotResult =
  | { status: "applied"; version: number; snapshot: Snapshot }
  | { status: "stale"; version: number; error?: unknown }
  | { status: "error"; version: number; error: unknown };

let snapshotVersion = 0;
let ruleMutationToken = 0;
const pendingRuleTokens = new Map<string, number>();

export const pendingRuleIds = signal<ReadonlySet<string>>(new Set());

export function getSnapshotVersion(): number {
  return snapshotVersion;
}

export function isRuleMutationPending(id: string): boolean {
  return pendingRuleTokens.has(id);
}

export function tryStartRuleMutation(id: string): number | null {
  if (pendingRuleTokens.has(id)) return null;
  const token = ++ruleMutationToken;
  pendingRuleTokens.set(id, token);
  pendingRuleIds.value = new Set(pendingRuleTokens.keys());
  return token;
}

export function finishRuleMutation(id: string, token: number): void {
  if (pendingRuleTokens.get(id) !== token) return;
  pendingRuleTokens.delete(id);
  pendingRuleIds.value = new Set(pendingRuleTokens.keys());
}

export async function refreshSnapshot(
  loader: () => Promise<Snapshot> = loadSnapshot,
): Promise<RefreshSnapshotResult> {
  const version = ++snapshotVersion;
  try {
    const data = await loader();
    if (version !== snapshotVersion) {
      return { status: "stale", version };
    }
    if (JSON.stringify(snapshot.value) !== JSON.stringify(data)) {
      snapshot.value = data;
    }
    return { status: "applied", version, snapshot: snapshot.value };
  } catch (error) {
    if (version !== snapshotVersion) {
      return { status: "stale", version, error };
    }
    return { status: "error", version, error };
  }
}

export function resetSnapshotStoreState(): void {
  snapshotVersion += 1;
  pendingRuleTokens.clear();
  pendingRuleIds.value = new Set();
}
