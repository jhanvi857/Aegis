package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aegis/go-services/api-gateway/storage"
	"gopkg.in/yaml.v3"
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

func TestShopKartCircuitBreakEndToEnd(t *testing.T) {
	InitState()
	Safety.Reset()
	store := storage.NewMemoryStore()
	SetAuthStore(store)

	raw, err := os.ReadFile("../../../configs/topologies/shopkart_onboarding.yaml")
	if err != nil {
		t.Fatalf("failed to read shopkart_onboarding.yaml: %v", err)
	}
	var topo struct {
		Nodes []struct {
			ID              string   `yaml:"id"`
			Name            string   `yaml:"name"`
			Type            string   `yaml:"type"`
			Dependencies    []string `yaml:"dependencies"`
			RecoveryBinding *struct {
				Executor       string   `yaml:"executor"`
				BaseURL        string   `yaml:"baseUrl"`
				AllowedActions []string `yaml:"allowedActions"`
			} `yaml:"recoveryBinding"`
		} `yaml:"nodes"`
	}
	if err := yaml.Unmarshal(raw, &topo); err != nil {
		t.Fatalf("failed to parse shopkart_onboarding.yaml: %v", err)
	}

	var circuitOpen atomic.Bool
	shopkartPayments := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/circuit-break" && r.Method == http.MethodPost {
			if r.Header.Get("X-Admin-Token") != "shopkart-secret" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			circuitOpen.Store(r.URL.Query().Get("enabled") != "false")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"circuit_breaker":"open","service":"payments"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer shopkartPayments.Close()

	var paymentsAllowed []string
	State.mu.Lock()
	for _, n := range topo.Nodes {
		State.Services[n.ID] = &Microservice{
			ID:           n.ID,
			Name:         n.Name,
			Type:         n.Type,
			Status:       "healthy",
			Replicas:     1,
			Dependencies: n.Dependencies,
		}
		State.ServiceOrder = append(State.ServiceOrder, n.ID)
		if n.ID == "payments" && n.RecoveryBinding != nil {
			paymentsAllowed = n.RecoveryBinding.AllowedActions
			State.Services[n.ID].Status = "critical"
			State.Services[n.ID].ErrorRate = 0.65
			State.Services[n.ID].Latency = 1200.0
		}
	}
	State.mu.Unlock()

	hasCB := false
	for _, a := range paymentsAllowed {
		if strings.EqualFold(a, "CIRCUIT_BREAK") {
			hasCB = true
		}
	}
	if !hasCB {
		t.Fatalf("shopkart_onboarding.yaml payments must allow CIRCUIT_BREAK, got %v", paymentsAllowed)
	}

	if err := store.UpsertService(context.Background(), &storage.TopologyService{
		ID:             "payments",
		Name:           "Payments Service",
		MonitoringMode: "auto_remediate",
		RecoveryBinding: &storage.RecoveryBinding{
			Executor:       "webhook",
			Target:         "payments",
			BaseURL:        shopkartPayments.URL,
			AuthToken:      "shopkart-secret",
			AllowedActions: paymentsAllowed,
		},
	}); err != nil {
		t.Fatalf("UpsertService failed: %v", err)
	}

	payload, _ := json.Marshal(map[string]interface{}{
		"actionId":        "rec-circuit_break-payments",
		"targetServiceId": "payments",
		"actionType":      "CIRCUIT_BREAK",
	})

	// 1. Dry-run must not trip the circuit breaker
	dryReq := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(payload))
	dryReq.Header.Set("X-Dry-Run", "true")
	dryRr := httptest.NewRecorder()
	ExecuteRecoveryHandler(dryRr, dryReq)
	if dryRr.Code != http.StatusOK || circuitOpen.Load() {
		t.Fatalf("dry-run failed or mutated circuit breaker: code=%d open=%v", dryRr.Code, circuitOpen.Load())
	}

	// 2. Approved execution trips the real ShopKart circuit breaker webhook
	execReq := httptest.NewRequest("POST", "/api/recovery/execute", bytes.NewBuffer(payload))
	execReq = execReq.WithContext(context.WithValue(execReq.Context(), CallerCtxKey, &storage.CallerContext{
		ActorID: "admin-1", Email: "admin@aegis", Role: storage.RoleAdmin,
	}))
	execRr := httptest.NewRecorder()
	ExecuteRecoveryHandler(execRr, execReq)
	if execRr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", execRr.Code, execRr.Body.String())
	}
	if !circuitOpen.Load() {
		t.Fatal("expected ShopKart payments circuit breaker to be open after CIRCUIT_BREAK execution")
	}

	// 3. Simulate fresh post-action telemetry confirming recovery after breaker tripped
	time.Sleep(15 * time.Millisecond)
	now := time.Now()
	State.mu.Lock()
	svc := State.Services["payments"]
	svc.Status = "healthy"
	svc.DataStatus = "fresh"
	svc.ErrorRate = 0.01
	svc.Latency = 25.0
	svc.LastIngestTime = now
	svc.ObservedSignals = []string{"error_rate", "latency"}
	svc.SignalLastSeen = map[string]time.Time{"error_rate": now, "latency": now}
	State.mu.Unlock()

	WaitForRecoveryVerifications()

	execs, err := store.ListRecoveryExecutions(context.Background(), 10)
	if err != nil || len(execs) == 0 {
		t.Fatalf("expected recovery execution record, got err=%v len=%d", err, len(execs))
	}
	if execs[0].Status != "Verified" {
		t.Fatalf("expected Verified status after fresh post-action telemetry, got %q", execs[0].Status)
	}
}

func TestCapabilityEnforcement_UndeclaredActionNeverOffered(t *testing.T) {
	setupTestState()
	now := time.Now()
	State.mu.Lock()
	State.Services["node-a"].Capabilities = "flush_cache"
	State.Services["node-a"].DataStatus = "fresh"
	State.Services["node-a"].LastIngestTime = now
	State.Services["node-a"].ObservedSignals = []string{"cpu", "error_rate"}
	State.Services["node-a"].SignalLastSeen = map[string]time.Time{"cpu": now, "error_rate": now}
	State.mu.Unlock()

	if actionAllowedForService("node-a", "SCALE_UP") {
		t.Fatal("undeclared SCALE_UP must not be allowed when only flush_cache is declared")
	}
	if !actionAllowedForService("node-a", "FLUSH_CACHE") {
		t.Fatal("declared FLUSH_CACHE must be allowed")
	}
}
