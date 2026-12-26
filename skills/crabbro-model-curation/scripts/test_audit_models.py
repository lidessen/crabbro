#!/usr/bin/env python3
"""Unit tests for audit-models.py effective redundancy and telemetry checks."""

import contextlib
import importlib.util
import io
import os
import sqlite3
import tempfile
import time
import unittest


def load_audit_module():
    path = os.path.join(os.path.dirname(__file__), "audit-models.py")
    spec = importlib.util.spec_from_file_location("audit_models", path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class TestAuditModelsRedundancy(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.mod = load_audit_module()

    def run_redundancy(self, routes, plans):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            err_count = self.mod.print_route_redundancy(routes, plans)
        return err_count, buf.getvalue()

    def test_exhausted_remote_quota_usage_pct_excluded(self):
        plans = [
            {"id": "p1", "enabled": True, "healthy": True, "remoteQuota": {"usagePct": 100.0, "stale": False}},
            {"id": "p2", "enabled": True, "healthy": True, "remoteQuota": {"usagePct": 40.0, "stale": False}},
        ]
        routes = [{
            "id": "worker",
            "enabled": True,
            "preset": "balanced",
            "targets": [{"plan": "p1", "enabled": True}, {"plan": "p2", "enabled": True}],
        }]
        errs, out = self.run_redundancy(routes, plans)
        self.assertEqual(errs, 1)
        self.assertIn("healthy_plans=['p2']", out)
        self.assertIn("exhausted_plans=['p1']", out)
        self.assertIn("[ERROR: <2 effective healthy plans]", out)

    def test_exhausted_remote_window_and_trend_excluded(self):
        plans = [
            {
                "id": "p1",
                "enabled": True,
                "healthy": True,
                "remoteQuota": {"stale": False, "windows": [{"name": "5h", "usagePct": 100}]},
            },
            {
                "id": "p2",
                "enabled": True,
                "healthy": True,
                "remoteQuota": {"stale": False, "windows": [{"name": "weekly", "trend": {"status": "exhausted"}}]},
            },
            {"id": "p3", "enabled": True, "healthy": True},
        ]
        routes = [{
            "id": "advisor",
            "enabled": True,
            "preset": "balanced",
            "targets": [{"plan": "p1"}, {"plan": "p2"}, {"plan": "p3"}],
        }]
        errs, out = self.run_redundancy(routes, plans)
        self.assertEqual(errs, 1)
        self.assertIn("healthy_plans=['p3']", out)
        self.assertIn("exhausted_plans=['p1', 'p2']", out)
        self.assertIn("[ERROR: <2 effective healthy plans]", out)

    def test_stale_remote_quota_does_not_exclude_plan(self):
        plans = [
            {"id": "p1", "enabled": True, "healthy": True, "remoteQuota": {"usagePct": 100.0, "stale": True}},
            {"id": "p2", "enabled": True, "healthy": True},
        ]
        routes = [{
            "id": "worker",
            "enabled": True,
            "preset": "balanced",
            "targets": [{"plan": "p1"}, {"plan": "p2"}],
        }]
        errs, out = self.run_redundancy(routes, plans)
        self.assertEqual(errs, 0)
        self.assertIn("healthy_plans=['p1', 'p2']", out)
        self.assertNotIn("ERROR", out)
        self.assertNotIn("WARN", out)

    def test_local_window_zero_remaining_excluded(self):
        plans = [
            {"id": "p1", "enabled": True, "healthy": True, "windows": [{"name": "hourly", "remainingRatio": 0.0}]},
            {"id": "p2", "enabled": True, "healthy": True, "windows": [{"name": "hourly", "remainingRatio": 0.5}]},
        ]
        routes = [{
            "id": "bulk",
            "enabled": True,
            "preset": "strict-failover",
            "targets": [{"plan": "p1"}, {"plan": "p2"}],
        }]
        errs, out = self.run_redundancy(routes, plans)
        self.assertEqual(errs, 1)
        self.assertIn("healthy_plans=['p2']", out)
        self.assertIn("exhausted_plans=['p1']", out)
        self.assertIn("[ERROR: <2 effective healthy plans]", out)

    def test_unhealthy_key_state_excluded(self):
        plans = [
            {"id": "p1", "enabled": True, "healthy": True, "keyState": {"healthy": False}},
            {"id": "p2", "enabled": True, "healthy": True, "keyState": {"healthy": True}},
        ]
        routes = [{
            "id": "review-glm",
            "enabled": True,
            "preset": "balanced",
            "targets": [{"plan": "p1"}, {"plan": "p2"}],
        }]
        errs, out = self.run_redundancy(routes, plans)
        self.assertEqual(errs, 1)
        self.assertIn("healthy_plans=['p2']", out)
        self.assertIn("[ERROR: <2 effective healthy plans]", out)

    def test_single_plan_strict_route_warns_not_errors(self):
        plans = [{"id": "p1", "enabled": True, "healthy": True}]
        routes = [{
            "id": "single",
            "enabled": True,
            "preset": "strict-failover",
            "targets": [{"plan": "p1"}],
        }]
        errs, out = self.run_redundancy(routes, plans)
        self.assertEqual(errs, 0)
        self.assertIn("[WARN: <2 healthy plans]", out)
        self.assertNotIn("[ERROR:", out)

    def test_usage_telemetry_surfaces_router_rejections(self):
        with tempfile.TemporaryDirectory() as td:
            db_path = os.path.join(td, "usage.db")
            con = sqlite3.connect(db_path)
            con.execute(
                """
                CREATE TABLE gateway_usage (
                  id INTEGER PRIMARY KEY AUTOINCREMENT,
                  ts INTEGER NOT NULL,
                  plan_id TEXT NOT NULL,
                  model TEXT NOT NULL,
                  protocol TEXT NOT NULL,
                  route_id TEXT NOT NULL,
                  session_key TEXT NOT NULL,
                  status INTEGER NOT NULL,
                  error_kind TEXT NOT NULL DEFAULT '',
                  input_tokens INTEGER NOT NULL DEFAULT 0,
                  output_tokens INTEGER NOT NULL DEFAULT 0,
                  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
                  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
                  reasoning_tokens INTEGER NOT NULL DEFAULT 0,
                  total_tokens INTEGER NOT NULL DEFAULT 0,
                  ttft_ms INTEGER NOT NULL DEFAULT 0,
                  duration_ms INTEGER NOT NULL DEFAULT 0,
                  gen_ms INTEGER NOT NULL DEFAULT 0,
                  is_retry INTEGER NOT NULL DEFAULT 0
                )
                """
            )
            now_ms = int(time.time() * 1000)
            con.executemany(
                "INSERT INTO gateway_usage (ts, plan_id, model, protocol, route_id, session_key, status, error_kind) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
                [
                    (now_ms, "p1", "m1", "anthropic", "worker", "", 200, ""),
                    (now_ms, "_router", "worker", "anthropic", "worker", "", 429, "quota_exhausted"),
                    (now_ms, "_router", "worker", "anthropic", "worker", "", 400, "context_overflow"),
                ],
            )
            con.commit()
            con.close()

            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                self.mod.print_usage_telemetry(db_path, 7)
            out = buf.getvalue()
            self.assertIn("_router", out)
            self.assertIn("0.0%", out)


if __name__ == "__main__":
    unittest.main()
