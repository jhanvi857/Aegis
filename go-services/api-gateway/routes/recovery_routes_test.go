package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aegis/go-services/api-gateway/storage"
)

func setupTestState() {
	InitState()
	Safety.Reset()
	SetAuthStore(storage.NewMemoryStore())
	State.mu.Lock()
	defer State.mu.Unlock()
	State.Services["node-a"] = &Microservice{
		ID:           "node-a",
		Name:         "Node A",
		Type:         "service",
		Status:       "critical",
		CPU:          95.0,
		Latency:      850.0,
		ErrorRate:    0.45,
		Replicas:     2,
		Dependencies: []string{"node-b"},
	}
	State.Services["node-b"] = &Microservice{
		ID:           "node-b",
		Name:         "Node B",
		Type:         "database",
		Status:       "degraded",
		CPU:          30.0,
		Latency:      45.0,
		ErrorRate:    0.05,
		Replicas:     1,
		Dependencies: []string{},
	}
	State.ServiceOrder = []string{"node-a", "node-b"}
}

func TestGetRecommendations_PolicyAndDifferentiation(t *testing.T) {
	setupTestState()

	req := httptest.NewRequest("GET", "/api/recovery/recommendations", nil)
	rr := httptest.NewRecorder()

	GetRecommendationsHandler(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rr.Code)
	}

	var recs []RecoveryAction
	if err := json.Unmarshal(rr.Body.Bytes(), &recs); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(recs) != 0 {
		t.Fatalf("services without fresh telemetry and owner recovery policy must not receive recommendations, got %d", len(recs))
	}
}

func TestExecuteRecovery_ApprovalGateEnforcement(t *testing.T) {
	setupTestState()

	// 1. Attempt executing HIGH risk action without approval -> should be blocked with 403
	payload, _ := json.Marshal(map[string]interface{}{
		"actionId":        "rec-reroute_traffic-node-a",
		"targetServiceId": "node-a",
		"actionType":      "reroute_traffic",
		"approved":        false,
	})

	req := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(payload))
	rr := httptest.NewRecorder()

	ExecuteRecoveryHandler(rr, req)

	if rr.Code != http.StatusConflict {
		t.Fatalf("missing owner policy must fail closed with 409 before approval, got %d", rr.Code)
	}

	// 2. Grant approval via /recovery/approve with approver identity
	approvePayload, _ := json.Marshal(map[string]interface{}{
		"actionId":        "rec-reroute_traffic-node-a",
		"targetServiceId": "node-a",
		"actionType":      "reroute_traffic",
		"approver":        "secops-lead@aegis",
	})
	appReq := httptest.NewRequest("POST", "/api/recovery/approve", bytes.NewBuffer(approvePayload))
	appReq = appReq.WithContext(context.WithValue(appReq.Context(), CallerCtxKey, &storage.CallerContext{
		ActorID: "secops-lead", Email: "secops-lead@aegis", Role: storage.RoleAdmin,
	}))
	appRr := httptest.NewRecorder()

	ApproveRecoveryHandler(appRr, appReq)
	if appRr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from approve handler, got %d. Body: %s", appRr.Code, appRr.Body.String())
	}

	// An approval record alone must not replace the owner-managed policy.
	execReq := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(payload))
	execRr := httptest.NewRecorder()

	ExecuteRecoveryHandler(execRr, execReq)
	if execRr.Code != http.StatusConflict {
		t.Fatalf("approval must not bypass missing owner policy; expected 409, got %d", execRr.Code)
	}
}

func TestRejectRecovery_RevokesApproval(t *testing.T) {
	setupTestState()

	actionID := "rec-scale-node-a"
	State.mu.Lock()
	State.ApprovedPlans[actionID] = true
	State.ApprovedRecords[actionID] = ApprovalRecord{
		ActionID:        actionID,
		TargetServiceID: "node-a",
		Approver:        "secops@aegis",
	}
	State.mu.Unlock()

	rejectPayload, _ := json.Marshal(map[string]interface{}{
		"actionId": actionID,
	})
	rejReq := httptest.NewRequest("POST", "/api/recovery/reject", bytes.NewBuffer(rejectPayload))
	rejRr := httptest.NewRecorder()

	RejectRecoveryHandler(rejRr, rejReq)

	if rejRr.Code != http.StatusOK {
		t.Fatalf("expected 200 from reject handler, got %d", rejRr.Code)
	}

	State.mu.RLock()
	hasPlan := State.ApprovedPlans[actionID]
	recIDLen := len(State.ApprovedRecords[actionID].ActionID)
	State.mu.RUnlock()

	if hasPlan || recIDLen > 0 {
		t.Errorf("expected approval to be removed after rejection")
	}
}

func TestExecuteRecovery_CannotBypassWithClientFlags(t *testing.T) {
	setupTestState()

	// Client sends approved: true in request body, but server has not approved
	payload, _ := json.Marshal(map[string]interface{}{
		"actionId":        "rec-reroute_traffic-node-a",
		"targetServiceId": "node-a",
		"actionType":      "reroute_traffic",
		"approved":        true,
		"force":           true,
	})

	req := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(payload))
	rr := httptest.NewRecorder()

	ExecuteRecoveryHandler(rr, req)

	if rr.Code != http.StatusConflict {
		t.Fatalf("client flags must not bypass missing owner policy; expected 409, got %d", rr.Code)
	}
}

func TestApproveRecoveryUsesAuthenticatedApproverIdentity(t *testing.T) {
	setupTestState()

	// The identity comes from the authenticated request, not a client supplied email.
	payload, _ := json.Marshal(map[string]interface{}{
		"actionId":        "rec-scale-node-a",
		"targetServiceId": "node-a",
		"approver":        "",
	})

	req := httptest.NewRequest("POST", "/api/recovery/approve", bytes.NewBuffer(payload))
	req = req.WithContext(context.WithValue(req.Context(), CallerCtxKey, &storage.CallerContext{
		ActorID: "admin-1", Email: "admin@aegis", Role: storage.RoleAdmin,
	}))
	rr := httptest.NewRecorder()

	ApproveRecoveryHandler(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 using authenticated approver identity, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := State.ApprovedRecords["rec-scale-node-a"].Approver; got != "admin@aegis" {
		t.Fatalf("approval should be attributed to authenticated operator, got %q", got)
	}

	spoofedPayload, _ := json.Marshal(map[string]interface{}{
		"actionId": "rec-scale-node-a-2", "targetServiceId": "node-a", "approver": "victim@aegis",
	})
	spoofedReq := httptest.NewRequest("POST", "/api/recovery/approve", bytes.NewBuffer(spoofedPayload))
	spoofedReq = spoofedReq.WithContext(context.WithValue(spoofedReq.Context(), CallerCtxKey, &storage.CallerContext{
		ActorID: "admin-1", Email: "admin@aegis", Role: storage.RoleAdmin,
	}))
	spoofedRr := httptest.NewRecorder()
	ApproveRecoveryHandler(spoofedRr, spoofedReq)
	if spoofedRr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed approver identity, got %d", spoofedRr.Code)
	}
}

func TestExecuteRecovery_TargetMismatchBlocked(t *testing.T) {
	setupTestState()

	actionID := "rec-scale-node-b"
	// Approved specifically for node-b
	State.mu.Lock()
	State.ApprovedRecords[actionID] = ApprovalRecord{
		ActionID:        actionID,
		TargetServiceID: "node-b",
		ActionType:      "scale",
		Approver:        "admin@aegis",
	}
	State.mu.Unlock()

	// Client attempts to execute this token against node-a
	payload, _ := json.Marshal(map[string]interface{}{
		"actionId":        actionID,
		"targetServiceId": "node-a",
		"actionType":      "scale",
	})

	req := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(payload))
	rr := httptest.NewRecorder()

	ExecuteRecoveryHandler(rr, req)

	if rr.Code != http.StatusConflict {
		t.Fatalf("approval record must not bypass missing owner policy; expected 409, got %d", rr.Code)
	}
}

func TestExecuteRecovery_NewActionsDryRunApprovalAndUnsupported(t *testing.T) {
	setupTestState()
	store := GetAuthStore()

	var webhookCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookCalls++
		if r.URL.Path == "/admin/kill-blocking-query" && r.URL.Query().Get("query_id") == "unsupported" {
			http.Error(w, "unsupported: no db access", http.StatusNotImplemented)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	if err := store.UpsertService(context.Background(), &storage.TopologyService{
		ID:             "node-b",
		Name:           "Node B",
		MonitoringMode: "auto_remediate",
		RecoveryBinding: &storage.RecoveryBinding{
			Executor:       "webhook",
			Target:         "node-b",
			BaseURL:        server.URL,
			AllowedActions: []string{"KILL_BLOCKING_QUERY", "FAILOVER", "CIRCUIT_BREAK"},
		},
	}); err != nil {
		t.Fatalf("UpsertService failed: %v", err)
	}

	for _, action := range []string{"KILL_BLOCKING_QUERY", "FAILOVER", "CIRCUIT_BREAK"} {
		Safety.Reset()
		callsBeforeDryRun := webhookCalls
		// 1. Dry-run via X-Dry-Run header must not call webhook
		body, _ := json.Marshal(map[string]interface{}{
			"actionId":        "rec-" + action + "-node-b",
			"targetServiceId": "node-b",
			"actionType":      action,
		})
		dryReq := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(body))
		dryReq.Header.Set("X-Dry-Run", "true")
		dryRr := httptest.NewRecorder()
		ExecuteRecoveryHandler(dryRr, dryReq)
		if dryRr.Code != http.StatusOK {
			t.Fatalf("%s dry-run expected 200, got %d: %s", action, dryRr.Code, dryRr.Body.String())
		}
		var dryResp map[string]interface{}
		_ = json.Unmarshal(dryRr.Body.Bytes(), &dryResp)
		if dryResp["dryRun"] != true || dryResp["requiresApproval"] != true {
			t.Fatalf("%s dry-run unexpected payload: %v", action, dryResp)
		}
		if webhookCalls != callsBeforeDryRun {
			t.Fatalf("%s dry-run must not invoke webhook", action)
		}

		// 2. Approval gate blocks unauthenticated/unapproved execution
		unapprovedReq := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(body))
		unapprovedRr := httptest.NewRecorder()
		ExecuteRecoveryHandler(unapprovedRr, unapprovedReq)
		if unapprovedRr.Code != http.StatusForbidden {
			t.Fatalf("%s without approval expected 403, got %d: %s", action, unapprovedRr.Code, unapprovedRr.Body.String())
		}

		// 3. Approved execution succeeds and dispatches webhook
		Safety.Reset()
		execReq := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(body))
		execReq = execReq.WithContext(context.WithValue(execReq.Context(), CallerCtxKey, &storage.CallerContext{
			ActorID: "admin-1", Email: "admin@aegis", Role: storage.RoleAdmin,
		}))
		execRr := httptest.NewRecorder()
		ExecuteRecoveryHandler(execRr, execReq)
		if execRr.Code != http.StatusOK {
			t.Fatalf("%s approved execution expected 200, got %d: %s", action, execRr.Code, execRr.Body.String())
		}
	}
	WaitForRecoveryVerifications()
	if webhookCalls != 3 {
		t.Fatalf("expected 3 webhook calls, got %d", webhookCalls)
	}

	// 4. Unsupported response from adapter/webhook returns 501, never success
	Safety.Reset()
	unsupBody, _ := json.Marshal(map[string]interface{}{
		"actionId":        "rec-kill_blocking_query-node-b",
		"targetServiceId": "node-b",
		"actionType":      "KILL_BLOCKING_QUERY",
		"parameters":      map[string]string{"query_id": "unsupported"},
	})
	unsupReq := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(unsupBody))
	unsupReq = unsupReq.WithContext(context.WithValue(unsupReq.Context(), CallerCtxKey, &storage.CallerContext{
		ActorID: "admin-1", Email: "admin@aegis", Role: storage.RoleAdmin,
	}))
	unsupRr := httptest.NewRecorder()
	ExecuteRecoveryHandler(unsupRr, unsupReq)
	if unsupRr.Code != http.StatusNotImplemented {
		t.Fatalf("unsupported action expected 501, got %d: %s", unsupRr.Code, unsupRr.Body.String())
	}
}
