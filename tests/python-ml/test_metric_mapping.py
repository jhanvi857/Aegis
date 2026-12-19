import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "python-ml"))
from detection.service_detector import ServiceDetector


class TestMetricMapping(unittest.TestCase):
    def test_default_metric_mapping_maps_otel_and_prometheus_names(self):
        detector = ServiceDetector()
        result = detector.observe(
            "orders",
            {
                "process.cpu.utilization": 92.0,
                "http.server.request.duration_ms": 450.0,
                "http.server.error_rate": 0.12,
            },
        )
        metrics = {ev["metric"] for ev in result["evidence"]}
        self.assertEqual(metrics, {"cpu_usage", "latency_ms", "error_rate"})

    def test_custom_metric_mapping_override_file(self):
        with tempfile.TemporaryDirectory() as tmpdir:
            cfg = Path(tmpdir) / "custom_mapping.yaml"
            cfg.write_text("metrics:\n  app_custom_cpu_pct: cpu\n  app_custom_err_ratio: error_rate\n", encoding="utf-8")
            with patch.dict(os.environ, {"AEGIS_METRIC_MAPPING": str(cfg)}):
                detector = ServiceDetector()
                result = detector.observe("svc-x", {"app_custom_cpu_pct": 91.0, "app_custom_err_ratio": 0.08})
                metrics = {ev["metric"] for ev in result["evidence"]}
                self.assertEqual(metrics, {"cpu_usage", "error_rate"})


if __name__ == "__main__":
    unittest.main()
