package recoveryexecutor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebhookExecutorContractAndHMAC(t *testing.T) {
	var gotSig, gotTS string
	var gotPayload ActionRequestPayload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-Aegis-Signature")
		gotTS = r.Header.Get("X-Aegis-Timestamp")
		if r.URL.Path != "/aegis/actions/scale_up" {
			t.Fatalf("unexpected contract path: %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotPayload); err != nil {
			t.Fatalf("invalid json payload: %v", err)
		}
		expectedSig := SignActionPayload("server-only-token", gotTS, raw)
		if gotSig != expectedSig {
			t.Fatalf("HMAC mismatch: got %q want %q", gotSig, expectedSig)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","details":"scaled"}`))
	}))
	defer server.Close()

	executor := NewWebhookExecutor(nil)
	result, err := executor.Execute(context.Background(), Action{ID: "act-123", Type: "SCALE_UP"}, Node{
		ID: "orders", BaseURL: server.URL, AuthToken: "server-only-token", Replicas: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.StatusCode != http.StatusOK || gotPayload.ActionID != "act-123" || gotPayload.Params["replicas"] != "3" {
		t.Fatalf("unexpected result/payload: %#v %#v", result, gotPayload)
	}
	if strings.Contains(result.Request, "server-only-token") {
		t.Fatal("request audit data must not contain the auth token")
	}
}

func TestWebhookExecutorOptionalPathOverride(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/custom/restart" {
			t.Fatalf("expected override path /custom/restart, got %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","details":"restarted"}`))
	}))
	defer server.Close()

	executor := NewWebhookExecutor(map[string]string{"RESTART": "/custom/restart"})
	if _, err := executor.Execute(context.Background(), Action{ID: "act-r1", Type: "RESTART"}, Node{ID: "orders", BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
}

func TestWebhookExecutorDoesNotRetryUnauthorized(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	_, err := NewWebhookExecutor(nil).Execute(context.Background(), Action{Type: "RESTART"}, Node{ID: "orders", BaseURL: server.URL})
	if err == nil || attempts != 1 {
		t.Fatalf("expected one unauthorized attempt, attempts=%d err=%v", attempts, err)
	}
}
