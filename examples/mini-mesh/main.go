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

type serviceSpec struct {
	name         string
	capabilities map[string]bool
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

func newServiceMux(spec serviceSpec, secret string) http.Handler {
	var mu sync.Mutex
	seen := make(map[string]actionResponse)
	execCount := 0

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","service":"` + spec.name + `"}`))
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
		if !spec.capabilities[actionType] {
			w.WriteHeader(http.StatusNotImplemented)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "unsupported", Details: spec.name + " does not support " + actionType})
			return
		}
		if req.DryRun {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(actionResponse{Status: "ok", Details: "dry-run ok for " + actionType + " on " + req.Target})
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
			Details: spec.name + " executed " + actionType + " on " + req.Target + " (seq=" + strconv.Itoa(execCount) + ")",
		}
		seen[req.ActionID] = resp
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	})
	return mux
}

func main() {
	gatewayAddr := flag.String("gateway-addr", ":18082", "gateway service listen address")
	ordersAddr := flag.String("orders-addr", ":18083", "orders service listen address")
	inventoryAddr := flag.String("inventory-addr", ":18084", "inventory service listen address")
	flag.Parse()

	secret := os.Getenv("AEGIS_ACTION_SECRET")
	if secret == "" {
		secret = "aegis-conformance-secret"
	}

	services := []struct {
		addr string
		spec serviceSpec
	}{
		{
			addr: *gatewayAddr,
			spec: serviceSpec{name: "gateway", capabilities: map[string]bool{"restart": true, "reroute_traffic": true, "circuit_break": true}},
		},
		{
			addr: *ordersAddr,
			spec: serviceSpec{name: "orders", capabilities: map[string]bool{"restart": true, "scale_up": true, "circuit_break": true}},
		},
		{
			addr: *inventoryAddr,
			spec: serviceSpec{name: "inventory", capabilities: map[string]bool{"restart": true, "increase_pool": true}},
		},
	}

	errCh := make(chan error, len(services))
	for _, svc := range services {
		s := svc
		go func() {
			log.Printf("[mini-mesh/%s] listening on %s", s.spec.name, s.addr)
			errCh <- http.ListenAndServe(s.addr, newServiceMux(s.spec, secret))
		}()
	}
	log.Fatal(<-errCh)
}
