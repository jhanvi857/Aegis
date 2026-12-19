"""
Risk Assessment and Decision Engine (Phase 4)
Evaluates anomalous telemetry metrics against rulebook specifications, selects remediation
actions, and computes risk scores and approval gates.
"""

import os
import yaml
from typing import Dict, Any, Iterable, List, Optional

try:
    from .diagnosis import diagnose_fault, get_candidate_actions
except (ImportError, ValueError):
    try:
        from decision_engine.diagnosis import diagnose_fault, get_candidate_actions
    except (ImportError, ValueError):
        diagnose_fault = None
        get_candidate_actions = None


class RiskAssessmentEngine:
    """
    Evaluates observed system anomalies against rulebook specifications to prescribe
    remediation actions and determine risk boundaries.
    """

    def __init__(self, rulebook_path: Optional[str] = None):
        if rulebook_path is None:
            # Resolve relative to current file
            base_dir = os.path.dirname(os.path.abspath(__file__))
            rulebook_path = os.path.join(base_dir, "rulebook.yaml")
        self.rulebook_path = rulebook_path
        self.rules = self._load_rules()

    def _load_rules(self) -> List[Dict[str, Any]]:
        """Loads and parses rulebook.yaml with graceful fallback defaults."""
        if os.path.exists(self.rulebook_path):
            try:
                with open(self.rulebook_path, "r", encoding="utf-8") as f:
                    data = yaml.safe_load(f)
                    if isinstance(data, dict) and "rules" in data:
                        return data["rules"]
            except Exception:
                pass

        # Fallback default rules (aligned with rulebook.yaml)
        return [
            {
                "id": "RULE_OOM_LEAK",
                "condition": {"metric": "memory_usage_percent", "operator": ">=", "threshold": 90.0},
                "action": {"type": "RESTART", "risk": "HIGH", "approval_required": True, "parameters": {"grace_period_sec": "5"}},
            },
            {
                "id": "RULE_HIGH_CPU_CASCADE",
                "condition": {"metric": "cpu_usage_percent", "operator": ">=", "threshold": 85.0},
                "action": {"type": "SCALE_UP", "risk": "LOW", "approval_required": False, "parameters": {"scale_increment": "2"}},
            },
            {
                "id": "RULE_HIGH_LATENCY_DEADLOCK",
                "condition": {"metric": "latency_p99_ms", "operator": ">=", "threshold": 300.0},
                "action": {"type": "REROUTE_TRAFFIC", "risk": "MEDIUM", "approval_required": True, "parameters": {"drain_timeout_sec": "10"}},
            },
            {
                "id": "RULE_CACHE_DEGRADATION",
                "condition": {"metric": "cache_miss_rate", "operator": ">=", "threshold": 0.70},
                "action": {"type": "FLUSH_CACHE", "risk": "LOW", "approval_required": False, "parameters": {"async_flush": "true"}},
            },
            {
                "id": "RULE_DB_POOL_EXHAUSTION",
                "condition": {"metric": "db_connection_wait_ms", "operator": ">=", "threshold": 500.0},
                "action": {"type": "INCREASE_POOL", "risk": "LOW", "approval_required": False, "parameters": {"pool_increment": "10"}},
            },
            {
                "id": "RULE_RUNAWAY_ERROR_CASCADE",
                "condition": {"metric": "error_rate", "operator": ">=", "threshold": 0.50},
                "action": {"type": "ISOLATE", "risk": "HIGH", "approval_required": True, "parameters": {"circuit_break": "open"}},
            },
        ]

    def evaluate_condition(self, condition: Dict[str, Any], metrics: Dict[str, float]) -> bool:
        """Evaluates a single rule condition against observed metrics, including sustained duration."""
        metric_name = condition.get("metric")
        if metric_name not in metrics:
            return False

        value = float(metrics[metric_name])
        threshold = float(condition.get("threshold", 0.0))
        op = condition.get("operator", ">=")

        matched = False
        if op == ">=":
            matched = value >= threshold
        elif op == ">":
            matched = value > threshold
        elif op == "<=":
            matched = value <= threshold
        elif op == "<":
            matched = value < threshold
        elif op == "==":
            matched = abs(value - threshold) < 1e-6

        if not matched:
            return False

        # Enforce sustained duration_sec if specified in rulebook condition
        required_duration = float(condition.get("duration_sec", 0))
        if required_duration > 0:
            observed_duration = float(metrics.get("sustained_duration_sec", metrics.get("duration_sec", 0.0)))
            # If observed duration was tracked and does not meet the sustained requirement, rule does not fire
            if observed_duration > 0 and observed_duration < required_duration:
                return False

        return True

    def match_rule(self, metrics: Dict[str, float]) -> Optional[Dict[str, Any]]:
        """Finds the first matching rule for the observed telemetry metrics."""
        for rule in self.rules:
            cond = rule.get("condition", {})
            if self.evaluate_condition(cond, metrics):
                return rule
        return None

    def assess_risk(
        self,
        target_node: str,
        action_type: str,
        blast_radius_size: int = 0,
        node_criticality: float = 0.5,
    ) -> Dict[str, Any]:
        """
        Assesses execution risk based on blast radius, action severity, and node criticality.
        Central hub nodes with significant blast radius are calibrated to HIGH risk to enforce gate approval.
        """
        # Base risk weights by action type
        severity_map = {
            "RESTART": 0.20,
            "SCALE_UP": 0.35,
            "FLUSH_CACHE": 0.25,
            "INCREASE_POOL": 0.30,
            "REROUTE_TRAFFIC": 0.75,
            "ISOLATE": 0.85,
        }
        base_severity = severity_map.get(action_type.upper(), 0.30)

        # Blast radius amplifier: each downstream node adds risk
        radius_penalty = min(0.35, blast_radius_size * 0.10)

        # Criticality amplifier (0.0 to 0.15)
        criticality_penalty = node_criticality * 0.15

        risk_score = round(min(1.0, base_severity + radius_penalty + criticality_penalty), 3)

        # High risk threshold:
        # 1. Total score >= 0.55
        # 2. Critical traffic routing/isolation actions
        # 3. Large blast radius (>= 3 downstream dependencies)
        # 4. Central hub node (criticality >= 0.70) with blast radius >= 2
        is_high_risk = (
            risk_score >= 0.55
            or action_type.upper() in ["REROUTE_TRAFFIC", "ISOLATE"]
            or blast_radius_size >= 3
            or (node_criticality >= 0.70 and blast_radius_size >= 2)
        )

        if is_high_risk:
            risk_level = "HIGH"
            requires_approval = True
            justification = (
                f"Action {action_type} on {target_node} carries risk score {risk_score:.2f} "
                f"(blast radius: {blast_radius_size} downstream nodes, criticality: {node_criticality:.2f}). "
                f"Requires human authorization."
            )
        elif risk_score >= 0.35:
            risk_level = "MEDIUM"
            requires_approval = True
            justification = (
                f"Moderate risk ({risk_score:.2f}) action {action_type} on {target_node}. "
                f"Requires human approval before execution."
            )
        else:
            risk_level = "LOW"
            requires_approval = False
            justification = (
                f"Low risk ({risk_score:.2f}) standard remediation {action_type} on {target_node}. Safe for autonomous execution."
            )

        return {
            "risk_level": risk_level,
            "risk_score": risk_score,
            "requires_approval": requires_approval,
            "justification": justification,
        }

    @staticmethod
    def _normalize_action(name: str) -> str:
        clean = str(name or "").strip().upper().replace("-", "_")
        aliases = {
            "SCALE": "SCALE_UP",
            "REROUTE": "REROUTE_TRAFFIC",
            "CIRCUIT_BREAKER": "CIRCUIT_BREAK",
            "POOL_EXPAND": "INCREASE_POOL",
        }
        return aliases.get(clean, clean)

    def recommend_action(
        self,
        target_node: str,
        metrics: Dict[str, float],
        blast_radius_size: int = 0,
        node_criticality: float = 0.5,
        fault_family: Optional[str] = None,
        allowed_capabilities: Optional[Iterable[str]] = None,
    ) -> Optional[Dict[str, Any]]:
        """
        Synthesizes fault diagnosis, rule evaluation, and risk assessment to produce a concrete recommendation.
        Diagnosis runs FIRST so specific fault families (e.g. database contention, crash) are never shadowed by
        broad fallback rule conditions (e.g. latency >= 1000 or error_rate >= 0.50).
        If allowed_capabilities is provided, only actions in that declared set are returned.
        """
        allowed_set = None
        if allowed_capabilities is not None:
            allowed_set = {self._normalize_action(c) for c in allowed_capabilities if str(c).strip()}
            if not allowed_set:
                return None

        family = fault_family
        if (not family or family == "nominal") and diagnose_fault is not None:
            diag = diagnose_fault(target_node, metrics)
            family = diag.get("fault_family")

        matched_rule_id = None
        params = {}

        # 1. Primary: If a specific fault family is identified, use fault_family_actions
        candidates = []
        expected_effect = ""
        reason = ""
        if family and family != "nominal" and get_candidate_actions is not None:
            candidates = get_candidate_actions(family)
            if candidates:
                chosen_candidate = None
                if allowed_set is not None:
                    for cand in candidates:
                        if self._normalize_action(cand.get("action", "")) in allowed_set:
                            chosen_candidate = cand
                            break
                    if chosen_candidate is None:
                        return None
                else:
                    chosen_candidate = candidates[0]
                action_type = chosen_candidate["action"]
                expected_effect = chosen_candidate.get("expected_effect", "")
                reason = chosen_candidate.get("reason", "")
                matched_rule_id = f"RULE_{family.upper()}"
                params = {"fault_family": family}
                # Check if rulebook has tuned parameters for this action
                for rule in self.rules:
                    if rule.get("action", {}).get("type") == action_type:
                        params.update(rule["action"].get("parameters", {}))
                        matched_rule_id = rule.get("id", matched_rule_id)
                        break
            else:
                # Unknown or unmapped fault family: advisory only, no executable action
                return None
        else:
            # 2. Secondary: If no specific fault family was detected, match generic rulebook rules
            matched = self.match_rule(metrics)
            if matched:
                action_info = matched["action"]
                action_type = action_info["type"]
                if allowed_set is not None and self._normalize_action(action_type) not in allowed_set:
                    return None
                params = dict(action_info.get("parameters", {}))
                matched_rule_id = matched["id"]
                reason = matched.get("description", "")
            else:
                # No fault detected and no rule matched: do not fabricate a default template action
                return None

        # Guard invariant: Never RESTART for contention or latency families
        if action_type == "RESTART" and family in ["database", "db_lock", "db_contention", "slow_query", "network_latency", "latency", "packet_loss", "cache", "cache_down"]:
            if family in ["database", "db_lock", "db_contention", "slow_query"]:
                action_type = "INCREASE_POOL"
            elif family in ["cache", "cache_down"]:
                action_type = "FLUSH_CACHE"
            else:
                action_type = "REROUTE_TRAFFIC"

        risk = self.assess_risk(target_node, action_type, blast_radius_size, node_criticality)

        return {
            "target_node": target_node,
            "action_type": action_type,
            "parameters": params,
            "risk": risk,
            "matched_rule_id": matched_rule_id,
            "fault_family": family,
            "candidates": candidates,
            "reason": reason,
            "expected_effect": expected_effect,
        }
