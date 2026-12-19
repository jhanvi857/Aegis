package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type actionRequest struct {
	ActionID string            `json:"action_id"`
	Target   string            `json:"target"`
	Params   map[string]string `json:"params"`
	DryRun   bool              `json:"dry_run"`
}

type actionResponse struct {
	Status  string `json:"status"`
	Details string `json:"details"`
}

func verifyHMAC(secret, ts string, body []byte, sig string) bool {
	epoch, err := strconv.ParseInt(strings.TrimSpace(ts), 10, 64)
	if err != nil {
		return false
	}
	if math.Abs(float64(time.Now().Unix()-epoch)) > 300 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(strings.TrimSpace(sig)))
}

func main() {
	addr := flag.String("addr", ":18081", "listen address")
	flag.Parse()

	secret := os.Getenv("AEGIS_ACTION_SECRET")
	if secret == "" {
		secret = "aegis-conformance-secret"
	}

	supported := map[string]bool{
		"restart":       true,
		"scale_up":      true,
		"flush_cache":   true,
		"circuit_break": true,
		"failover":      true,
	}

	var mu sync.Mutex
	seen := make(map[string]actionResponse)
	execCount := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","app":"shopkart-example"}`))
	})

	mux.HandleFunc("/aegis/actions/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "failed", Details: "method not allowed"})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 65536))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "failed", Details: "unreadable body"})
			return
		}
		if !verifyHMAC(secret, r.Header.Get("X-Aegis-Timestamp"), raw, r.Header.Get("X-Aegis-Signature")) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "failed", Details: "invalid or expired HMAC signature"})
			return
		}
		var req actionRequest
		if err := json.Unmarshal(raw, &req); err != nil || strings.TrimSpace(req.ActionID) == "" || strings.TrimSpace(req.Target) == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "failed", Details: "action_id and target are required"})
			return
		}
		actionType := strings.ToLower(strings.TrimPrefix(r.URL.Path, "/aegis/actions/"))
		if !supported[actionType] {
			w.WriteHeader(http.StatusNotImplemented)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "unsupported", Details: "shopkart example does not support " + actionType})
			return
		}
		if req.DryRun {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "ok", Details: "dry-run validated for " + actionType + " on " + req.Target})
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if prev, ok := seen[req.ActionID]; ok {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(prev)
			return
		}
		execCount++
		resp := actionResponse{
			Status:  "ok",
			Details: "shopkart executed " + actionType + " on " + req.Target + " (seq=" + strconv.Itoa(execCount) + ")",
		}
		seen[req.ActionID] = resp
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	})

	log.Printf("[shopkart-example] listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}
