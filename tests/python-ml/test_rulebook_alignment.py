import os
import re
import sys
import unittest
from pathlib import Path

import yaml

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO_ROOT / "python-ml"))

from decision_engine.risk_assessment import RiskAssessmentEngine


def _normalize_action(name: str) -> str:
    clean = name.strip().upper().replace("-", "_")
    if clean == "SCALE":
        return "SCALE_UP"
    return clean


class TestRulebookAlignment(unittest.TestCase):
    def setUp(self) -> None:
        rulebook_path = REPO_ROOT / "python-ml" / "decision_engine" / "rulebook.yaml"
        with rulebook_path.open(encoding="utf-8") as f:
            self.rulebook = yaml.safe_load(f)

        # Build canonical (risk, approval_required) map from rulebook.yaml fault_family_actions
        self.rulebook_actions = {}
        for _, entries in (self.rulebook.get("fault_family_actions") or {}).items():
            for entry in entries:
                act = _normalize_action(entry["action"])
                self.rulebook_actions[act] = (
                    entry["risk"].strip().upper(),
                    bool(entry["approval_required"]),
                )
        for rule in self.rulebook.get("rules") or []:
            act = _normalize_action(rule["action"]["type"])
            self.rulebook_actions.setdefault(
                act,
                (rule["action"]["risk"].strip().upper(), bool(rule["action"]["approval_required"])),
            )

    def test_readme_table_matches_rulebook(self) -> None:
        readme_text = (REPO_ROOT / "README.md").read_text(encoding="utf-8")
        section_match = re.search(
            r"### 7\. Rulebook and Action Mapping[^\n]*\n[^\n]*\n\n\| Fault Family \|[^\n]*\n\|---\|[^\n]*\n((?:\|[^\n]*\n)+)",
            readme_text,
        )
        self.assertIsNotNone(section_match, "Could not find Rulebook and Action Mapping table in README.md")
        rows = section_match.group(1).strip().splitlines()
        self.assertGreaterEqual(len(rows), 8)

        for row in rows:
            cols = [c.strip().strip("`") for c in row.strip("|").split("|")]
            self.assertEqual(len(cols), 4, f"Unexpected README table row: {row}")
            fault_family, action_raw, risk_raw, approval_raw = cols
            action = _normalize_action(action_raw)
            risk = risk_raw.upper()
            approval = approval_raw.lower() == "yes"

            self.assertIn(action, self.rulebook_actions, f"README action {action} missing from rulebook.yaml")
            if action == "RESTART":
                # RESTART is HIGH in crash/memory_leak rules and MEDIUM as secondary cpu_stress escalation
                self.assertIn(risk, {"HIGH", "MEDIUM"})
                self.assertTrue(approval)
                continue
            expected_risk, expected_approval = self.rulebook_actions[action]
            self.assertEqual(
                (risk, approval),
                (expected_risk, expected_approval),
                f"README row for {fault_family}/{action} ({risk}, {approval}) != rulebook.yaml ({expected_risk}, {expected_approval})",
            )

    def test_policy_go_matches_rulebook(self) -> None:
        policy_text = (REPO_ROOT / "go-services" / "api-gateway" / "routes" / "policy.go").read_text(encoding="utf-8")
        pattern = re.compile(
            r'"([A-Z_]+)":\s*\{\s*ActionType:\s*"([A-Z_]+)".*?BaseRiskLevel:\s*"([A-Z]+)",\s*ApprovalRequired:\s*(true|false)',
            re.DOTALL,
        )
        go_policies = {}
        for key, _, risk, approval in pattern.findall(policy_text):
            go_policies[_normalize_action(key)] = (risk, approval == "true")

        for action in ("FLUSH_CACHE", "INCREASE_POOL", "SCALE_UP", "FAILOVER", "KILL_BLOCKING_QUERY", "REROUTE_TRAFFIC", "CIRCUIT_BREAK", "ISOLATE"):
            self.assertIn(action, go_policies, f"{action} missing from policy.go CanonicalRulebook")
            self.assertEqual(
                go_policies[action],
                self.rulebook_actions[action],
                f"policy.go {action} {go_policies[action]} != rulebook.yaml {self.rulebook_actions[action]}",
            )

    def test_risk_assessment_fallback_matches_rulebook_for_cache_and_pool(self) -> None:
        engine = RiskAssessmentEngine(rulebook_path=os.path.join(os.path.dirname(__file__), "nonexistent.yaml"))
        by_action = {_normalize_action(r["action"]["type"]): (r["action"]["risk"], r["action"]["approval_required"]) for r in engine.rules}
        self.assertEqual(by_action["FLUSH_CACHE"], ("LOW", False))
        self.assertEqual(by_action["INCREASE_POOL"], ("LOW", False))
        self.assertEqual(by_action["SCALE_UP"], ("LOW", False))
        self.assertEqual(by_action["REROUTE_TRAFFIC"], ("MEDIUM", True))
        self.assertEqual(by_action["ISOLATE"], ("HIGH", True))


if __name__ == "__main__":
    unittest.main()
