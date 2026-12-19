import os
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from unittest.mock import patch

import joblib
import numpy as np
from sklearn.ensemble import RandomForestClassifier

sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(__file__), "../../python-ml")))
from serving.baseline_engine import PredictionEngine
from serving.incident_models import IncidentModels


def _write_synthetic_model_artifact(path: str) -> None:
    X = np.array([
        [10.0, 15.0, 20.0, 25.0, 0.0, 0.0],
        [95.0, 98.0, 1200.0, 1500.0, 0.15, 0.20],
        [20.0, 25.0, 30.0, 35.0, 0.01, 0.01],
        [90.0, 94.0, 900.0, 1100.0, 0.12, 0.15],
    ])
    y_root = np.array([0, 1, 0, 1])
    y_fault = np.array(["nominal", "cpu_stress", "nominal", "cpu_stress"])
    root_model = RandomForestClassifier(n_estimators=10, random_state=42).fit(X, y_root)
    fault_model = RandomForestClassifier(n_estimators=10, random_state=42).fit(X, y_fault)
    artifact = {
        "schema_version": 1,
        "model_type": "RandomForest",
        "root_model": root_model,
        "fault_model": fault_model,
        "features": ["cpu_mean", "cpu_max", "latency_ms_mean", "latency_ms_max", "error_rate_mean", "error_rate_max"],
        "min_feature_coverage": 0.5,
        "root_threshold": 0.3,
        "fault_classes": ["cpu_stress", "nominal"],
        "fault_map": {"cpu_stress": "cpu_saturation", "nominal": "nominal"},
        "models": {"root_cause": "rf-test", "fault_family": "rf-test"},
    }
    joblib.dump(artifact, path)


class TestBaselineEngine(unittest.TestCase):
    def setUp(self):
        self.engine = PredictionEngine()

    def test_missing_telemetry_is_not_reported_as_anomaly(self):
        result = self.engine.predict({
            "node_ids": ["svc-a"],
            "snapshot": {"nodes": [{"id": "svc-a", "metrics": {}}], "edges": []},
        })
        self.assertEqual(result["engine"], "baseline")
        self.assertEqual(result["failure_predictions"], [])
        self.assertEqual(result["root_causes"], [])
        self.assertIsNone(result["recovery_plan"])
        self.assertTrue(len(result["fallback_reason"]) > 0)

    def test_detected_symptom_has_evidence_and_rca_stays_uncertain(self):
        engine = PredictionEngine()
        engine.incident_models = None
        engine.incident_models_load_error = "forced baseline for test"
        result = engine.predict({
            "node_ids": ["caller", "dependency"],
            "snapshot": {
                "nodes": [
                    {"id": "caller", "metrics": {"error_rate": 0.01}},
                    {"id": "dependency", "metrics": {"error_rate": 0.20}},
                ],
                "edges": [{"source": "caller", "target": "dependency", "relationship": "calls"}],
            },
        })
        self.assertEqual(result["engine"], "baseline")
        self.assertEqual(len(result["root_causes"]), 1)
        candidate = result["root_causes"][0]
        self.assertEqual(candidate["node_id"], "dependency")
        self.assertIn("error_rate", candidate["contributing_metrics"])
        self.assertGreater(candidate["ranking_score"], 0)
        self.assertEqual(candidate["probability"], 0.0)
        self.assertIn("does not establish causality", candidate["explanation"])
        self.assertIn("inconclusive", candidate["uncertainty"])
        plan = result["recovery_plan"]
        if plan:
            self.assertTrue(all(action["target_node_id"] == "dependency" for action in plan["actions"]))

    def test_trained_model_inference_path(self):
        with tempfile.TemporaryDirectory() as tmpdir:
            model_path = os.path.join(tmpdir, "incident_models.joblib")
            _write_synthetic_model_artifact(model_path)
            with patch.dict(os.environ, {"AEGIS_MODEL_PATH": model_path}):
                engine = PredictionEngine()
                result = engine.predict({
                    "node_ids": ["worker"],
                    "snapshot": {
                        "nodes": [{
                            "id": "worker",
                            "status": "degraded",
                            "metrics": {
                                "cpu_usage": 95.0,
                                "p95_latency_ms": 1200.0,
                                "error_rate": 0.15,
                            },
                        }],
                        "edges": [],
                    },
                })
                self.assertTrue(result["engine"].startswith("trained:"))
                self.assertEqual(result["fallback_reason"], "")
                self.assertTrue(len(result["failure_predictions"]) > 0)
                self.assertTrue(len(result["root_causes"]) > 0)

    def test_configured_engine_baseline_fallback(self):
        with patch.dict(os.environ, {"AEGIS_ENGINE": "baseline"}):
            result = self.engine.predict({
                "node_ids": ["worker"],
                "snapshot": {
                    "nodes": [{
                        "id": "worker",
                        "status": "degraded",
                        "metrics": {
                            "cpu_usage": 95.0,
                            "p95_latency_ms": 1200.0,
                            "error_rate": 0.15,
                        },
                    }],
                    "edges": [],
                },
            })
            self.assertEqual(result["engine"], "baseline")
            self.assertIn("AEGIS_ENGINE=baseline", result["fallback_reason"])

    def test_fallback_when_artifact_missing(self):
        with patch.dict(os.environ, {"AEGIS_MODEL_PATH": "non_existent_model.joblib"}):
            engine = PredictionEngine()
            result = engine.predict({
                "node_ids": ["worker"],
                "snapshot": {
                    "nodes": [{"id": "worker", "metrics": {"cpu_usage": 95.0, "latency_ms": 1000.0}}],
                    "edges": [],
                },
            })
            self.assertEqual(result["engine"], "baseline")
            self.assertIn("artifact file not found", result["fallback_reason"])

    def test_fallback_when_coverage_below_minimum(self):
        with tempfile.TemporaryDirectory() as tmpdir:
            model_path = os.path.join(tmpdir, "incident_models.joblib")
            _write_synthetic_model_artifact(model_path)
            with patch.dict(os.environ, {"AEGIS_MODEL_PATH": model_path}):
                engine = PredictionEngine()
                result = engine.predict({
                    "node_ids": ["worker"],
                    "snapshot": {
                        "nodes": [{"id": "worker", "metrics": {"cpu_usage": 95.0}}],
                        "edges": [],
                    },
                })
                self.assertEqual(result["engine"], "baseline")
                self.assertIn("coverage", result["fallback_reason"])

    def test_fallback_when_artifact_corrupt(self):
        import tempfile
        with tempfile.NamedTemporaryFile(suffix=".joblib", delete=False) as f:
            f.write(b"not a valid joblib file content")
            corrupt_path = f.name
        try:
            with patch.dict(os.environ, {"AEGIS_MODEL_PATH": corrupt_path}):
                engine = PredictionEngine()
                self.assertIsNone(engine.incident_models)
                self.assertIn("corrupt or invalid artifact", engine.incident_models_load_error)
                result = engine.predict({
                    "node_ids": ["worker"],
                    "snapshot": {"nodes": [{"id": "worker", "metrics": {"cpu_usage": 90.0}}], "edges": []},
                })
                self.assertEqual(result["engine"], "baseline")
        finally:
            if os.path.exists(corrupt_path):
                os.remove(corrupt_path)

    def test_bfs_impact_is_potential_not_a_failure_assertion(self):
        impact = PredictionEngine._blast_radius(
            __import__("networkx").DiGraph([("a", "b"), ("b", "c"), ("x", "c")]), ["a"]
        )
        self.assertEqual([item["path_nodes"] for item in impact], [["a", "b"], ["a", "b", "c"]])
        self.assertTrue(all(item["potential_impact"] for item in impact))
        self.assertTrue(all(item["propagation_risk"] == 0 for item in impact))

    def test_eta_rising_flat_falling_and_insufficient_series(self):
        with patch.dict(os.environ, {"AEGIS_ENGINE": "baseline"}):
            engine = PredictionEngine()
            base_ns = 1_700_000_000_000_000_000
            # Rising cpu_usage: 50, 55, 60, 65, 70 at 10s intervals -> slope = 0.5/s, threshold=85 -> ETA ~30s
            rising_points = [
                {"service_id": "svc-rising", "metric_name": "cpu_usage", "value": 50.0 + 5.0 * i, "timestamp_unix_nano": base_ns + i * 10_000_000_000}
                for i in range(5)
            ]
            # Flat cpu_usage: 50, 50, 50, 50 -> ETA = -1
            flat_points = [
                {"service_id": "svc-flat", "metric_name": "cpu_usage", "value": 50.0, "timestamp_unix_nano": base_ns + i * 10_000_000_000}
                for i in range(4)
            ]
            # Falling cpu_usage: 80, 75, 70, 65 -> ETA = -1
            falling_points = [
                {"service_id": "svc-falling", "metric_name": "cpu_usage", "value": 80.0 - 5.0 * i, "timestamp_unix_nano": base_ns + i * 10_000_000_000}
                for i in range(4)
            ]
            # Too few points (2 points) -> ETA = -1
            short_points = [
                {"service_id": "svc-short", "metric_name": "cpu_usage", "value": 60.0 + 10.0 * i, "timestamp_unix_nano": base_ns + i * 10_000_000_000}
                for i in range(2)
            ]
            result = engine.predict(
                {
                    "node_ids": ["svc-rising", "svc-flat", "svc-falling", "svc-short"],
                    "snapshot": {"nodes": [], "edges": []},
                },
                telemetry_batch={"metrics": rising_points + flat_points + falling_points + short_points},
            )
            preds = {fp["node_id"]: fp for fp in result["failure_predictions"]}
            self.assertEqual(preds["svc-rising"]["estimated_time_to_failure_sec"], 30)
            self.assertGreater(preds["svc-rising"]["confidence"], 0.4)
            self.assertEqual(preds["svc-flat"]["estimated_time_to_failure_sec"], -1)
            self.assertEqual(preds["svc-flat"]["confidence"], 0.0)
            self.assertEqual(preds["svc-falling"]["estimated_time_to_failure_sec"], -1)
            self.assertEqual(preds["svc-falling"]["confidence"], 0.0)
            self.assertEqual(preds["svc-short"]["estimated_time_to_failure_sec"], -1)
            self.assertEqual(preds["svc-short"]["confidence"], 0.0)


if __name__ == "__main__":
    unittest.main()
