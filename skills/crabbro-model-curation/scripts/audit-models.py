#!/usr/bin/env python3
"""Audit Crabbro gateway plan quotas, post-TTFT usage.db telemetry, and route redundancy."""

import argparse
import json
import os
import sqlite3
import subprocess
import sys
import time


def load_json(cmd):
    out = subprocess.check_output(cmd, text=True)
    return json.loads(out)


def print_quota_summary(plans):
    print("=== 1. Live Gateway Plan Quota & Pace Summary ===")
    print(f"{'PLAN':<18} {'ENABLED':<8} {'HEALTHY':<8} {'INFLIGHT':>8} {'USAGE/BALANCE':<24} {'WINDOWS'}")
    print("-" * 100)
    for p in plans:
        rq = p.get("remoteQuota") or {}
        bal = rq.get("balance") or (
            f"{rq['usagePct']:.1f}%" if isinstance(rq.get("usagePct"), (int, float)) else "-"
        )
        win_parts = []
        for w in rq.get("windows") or []:
            name = w.get("name", "win")
            u = w.get("usagePct")
            st = (w.get("trend") or {}).get("status") or w.get("note") or ""
            if isinstance(u, (int, float)):
                win_parts.append(f"{name}:{u:.0f}%({st})" if st else f"{name}:{u:.0f}%")
            elif st:
                win_parts.append(f"{name}({st})")
        print(
            f"{p['id']:<18} {str(p.get('enabled', True)):<8} {str(p.get('healthy')):<8} "
            f"{p.get('inFlight', 0):>8} {str(bal):<24} {', '.join(win_parts) or '-'}"
        )
    print()


def print_usage_telemetry(db_path, days):
    if not os.path.exists(db_path):
        print(f"usage db not found at {db_path}", file=sys.stderr)
        return
    con = sqlite3.connect(db_path)
    cutoff_ms = int((time.time() - days * 86400) * 1000)
    rows = con.execute(
        """
        SELECT plan_id, model, protocol,
               COUNT(*) AS reqs,
               SUM(CASE WHEN status BETWEEN 200 AND 299 THEN 1 ELSE 0 END) AS ok,
               SUM(CASE WHEN status >= 400 OR status = 0 THEN 1 ELSE 0 END) AS err,
               ROUND(AVG(CASE WHEN status BETWEEN 200 AND 299 AND ttft_ms > 0 THEN ttft_ms END)) AS ttft_ms,
               ROUND(AVG(CASE WHEN status BETWEEN 200 AND 299 AND gen_ms > 200 AND (output_tokens + reasoning_tokens) > 20
                         THEN ((output_tokens + reasoning_tokens) * 1000.0 / gen_ms) END), 1) AS tok_s
        FROM gateway_usage
        WHERE ts >= ?
        GROUP BY plan_id, model, protocol
        ORDER BY reqs DESC;
        """,
        (cutoff_ms,),
    ).fetchall()
    print(f"=== 2. Empirical Telemetry (Last {days}d · Pure Post-TTFT tok/s) ===")
    print(f"{'PLAN':<16} {'MODEL':<32} {'PROTO':<16} {'REQS':>6} {'OK%':>6} {'ERR':>5} {'TTFT(ms)':>9} {'TOK/S':>7} {'FLAG'}")
    print("-" * 114)
    for plan_id, model, proto, reqs, ok, err, ttft, tok_s in rows:
        ok_pct = (ok * 100.0 / reqs) if reqs else 0.0
        flag = ""
        if reqs >= 5 and ok_pct < 85.0:
            flag = "EVICT/SCOPE-PROTO"
        elif ttft and ttft > 5000:
            flag = "HIGH-TTFT"
        print(
            f"{plan_id:<16} {model[:32]:<32} {proto:<16} {reqs:>6} {ok_pct:>5.1f}% {err:>5} "
            f"{str(int(ttft) if ttft else '-'):>9} {str(tok_s if tok_s else '-'):>7} {flag}"
        )
    print()


def is_plan_quota_exhausted(plan):
    rq = plan.get("remoteQuota") or {}
    if rq and not rq.get("stale", False):
        u = rq.get("usagePct")
        if isinstance(u, (int, float)) and u >= 100:
            return True
        for w in rq.get("windows") or []:
            wu = w.get("usagePct")
            if isinstance(wu, (int, float)) and wu >= 100:
                return True
            if (w.get("trend") or {}).get("status") == "exhausted":
                return True
    for w in plan.get("windows") or []:
        rem = w.get("remainingRatio")
        if isinstance(rem, (int, float)) and rem <= 0:
            return True
    return False


def is_plan_effectively_healthy(plan):
    if not plan.get("enabled", True) or not plan.get("healthy", False):
        return False
    ks = plan.get("keyState")
    if isinstance(ks, dict) and not ks.get("healthy", True):
        return False
    return not is_plan_quota_exhausted(plan)


def format_alert(text, is_error=False):
    if is_error and sys.stdout.isatty():
        return f"\033[31m{text}\033[0m"
    return text


def print_route_redundancy(routes, plans):
    plan_ok = {p["id"]: is_plan_effectively_healthy(p) for p in plans}
    plan_exhausted = {p["id"]: is_plan_quota_exhausted(p) for p in plans}
    print("=== 3. Route Multi-Plan Redundancy Check ===")
    error_count = 0
    for r in routes:
        if not r.get("enabled", True):
            continue
        targets = [t for t in r.get("targets", []) if t.get("enabled", True)]
        configured_plans = sorted({t["plan"] for t in targets})
        distinct_plans = [p for p in configured_plans if plan_ok.get(p, False)]
        exhausted_plans = [p for p in configured_plans if plan_exhausted.get(p, False)]
        is_multi_active = len(configured_plans) >= 2 or r.get("preset") == "balanced"
        alert = ""
        if len(distinct_plans) < 2:
            if is_multi_active:
                error_count += 1
                alert = "  " + format_alert("[ERROR: <2 effective healthy plans]", is_error=True)
            else:
                alert = "  [WARN: <2 healthy plans]"
        extra = f" exhausted_plans={exhausted_plans}" if exhausted_plans else ""
        print(
            f"  - {r['id']:<22} preset={r.get('preset','?'):<16} "
            f"targets={len(targets):<2} healthy_plans={distinct_plans}{extra}{alert}"
        )
    print()
    return error_count


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--days", type=int, default=7, help="Lookback window in days for usage.db telemetry")
    ap.add_argument("--db", default=os.path.expanduser("~/.crabbro/gateway/usage.db"), help="Path to Crabbro usage.db")
    args = ap.parse_args()

    plans = load_json(["crabbro", "gateway", "plans"]).get("plans", [])
    routes = load_json(["crabbro", "gateway", "routes"]).get("routes", [])
    print_quota_summary(plans)
    print_usage_telemetry(args.db, args.days)
    print_route_redundancy(routes, plans)


if __name__ == "__main__":
    main()
