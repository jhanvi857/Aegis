package recoveryexecutor

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Action struct {
	ID         string
	Type       string
	Parameters map[string]string
	DryRun     bool
}

type ActionRequestPayload struct {
	ActionID string            `json:"action_id"`
	Target   string            `json:"target"`
	Params   map[string]string `json:"params,omitempty"`
	DryRun   bool              `json:"dry_run"`
}

type ActionResponsePayload struct {
	Status    string `json:"status"`
	Details   string `json:"details"`
	Simulated bool   `json:"simulated,omitempty"`
}

type Node struct {
	ID        string
	Executor  string
	BaseURL   string
	AuthToken string
	Replicas  int
}

type Result struct {
	StatusCode int
	Request    string
	Response   string
	Simulated  bool
	Latency    time.Duration
}

type RecoveryExecutor interface {
	Execute(ctx context.Context, action Action, node Node) (Result, error)
}

type WebhookExecutor struct {
	Client  *http.Client
	Timeout time.Duration
	Retries int
	Paths   map[string]string
}

type YAMLConfig struct {
	Actions        map[string]string `yaml:"actions"`
	TimeoutSeconds int               `yaml:"timeout_seconds"`
	Retries        int               `yaml:"retries"`
}

func LoadWebhookConfig(data []byte) (*WebhookExecutor, error) {
	cfg := YAMLConfig{}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("invalid recovery executor config: %w", err)
	}
	executor := NewWebhookExecutor(cfg.Actions)
	if cfg.TimeoutSeconds > 0 {
		executor.Timeout = time.Duration(cfg.TimeoutSeconds) * time.Second
		executor.Client = &http.Client{Timeout: executor.Timeout}
	}
	if cfg.Retries >= 0 {
		executor.Retries = cfg.Retries
	}
	return executor, nil
}

func NewWebhookExecutor(paths map[string]string) *WebhookExecutor {
	copied := make(map[string]string, len(paths))
	for k, v := range paths {
		copied[strings.ToUpper(strings.TrimSpace(k))] = v
	}
	return &WebhookExecutor{Client: &http.Client{Timeout: 5 * time.Second}, Timeout: 5 * time.Second, Retries: 2, Paths: copied}
}

func SignActionPayload(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (e *WebhookExecutor) Execute(ctx context.Context, action Action, node Node) (Result, error) {
	base, err := url.Parse(strings.TrimRight(strings.TrimSpace(node.BaseURL), "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return Result{}, fmt.Errorf("invalid webhook base URL for node %s", node.ID)
	}
	name := strings.ToUpper(strings.TrimSpace(action.Type))
	if name == "SCALE" {
		name = "SCALE_UP"
	}
	switch name {
	case "RESTART", "SCALE_UP", "FLUSH_CACHE", "INCREASE_POOL", "REROUTE_TRAFFIC", "KILL_BLOCKING_QUERY", "FAILOVER", "CIRCUIT_BREAK":
	default:
		if _, ok := e.Paths[name]; !ok {
			return Result{}, fmt.Errorf("unsupported recovery action %q", action.Type)
		}
	}

	path, hasOverride := e.Paths[name]
	if !hasOverride || strings.TrimSpace(path) == "" {
		path = "/aegis/actions/" + strings.ToLower(name)
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(path, "/")

	params := make(map[string]string, len(action.Parameters))
	for k, v := range action.Parameters {
		params[k] = v
	}
	switch name {
	case "SCALE_UP":
		replicas := node.Replicas + 1
		if raw := params["replicas"]; raw != "" {
			if parsed, parseErr := strconv.Atoi(raw); parseErr == nil {
				replicas = parsed
			}
		}
		params["replicas"] = strconv.Itoa(replicas)
	case "INCREASE_POOL":
		n := params["n"]
		if n == "" {
			n = params["pool_size"]
		}
		if n == "" && hasOverride {
			return Result{}, errors.New("INCREASE_POOL requires parameter n")
		}
		if n != "" {
			params["n"] = n
		}
	case "CIRCUIT_BREAK":
		if params["enabled"] == "" {
			params["enabled"] = "true"
		}
	}

	actionID := strings.TrimSpace(action.ID)
	if actionID == "" {
		actionID = fmt.Sprintf("act-%d", time.Now().UnixNano())
	}
	payload := ActionRequestPayload{
		ActionID: actionID,
		Target:   node.ID,
		Params:   params,
		DryRun:   action.DryRun,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Result{}, err
	}
	requestURL := base.String()

	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: e.Timeout}
	}
	retries := e.Retries
	start := time.Now()
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		req, requestErr := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(bodyBytes))
		if requestErr != nil {
			return Result{}, requestErr
		}
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Aegis-Timestamp", ts)
		req.Header.Set("X-Aegis-Signature", SignActionPayload(node.AuthToken, ts, bodyBytes))
		if node.AuthToken != "" {
			req.Header.Set("X-Admin-Token", node.AuthToken)
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			lastErr = fmt.Errorf("webhook request failed: %w", doErr)
		} else {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			result := Result{StatusCode: resp.StatusCode, Request: requestURL, Response: string(body), Latency: time.Since(start)}
			var parsed ActionResponsePayload
			hasJSON := json.Unmarshal(body, &parsed) == nil && parsed.Status != ""
			if resp.StatusCode == http.StatusNotImplemented || (hasJSON && parsed.Status == "unsupported") {
				return result, fmt.Errorf("unsupported: %s", parsed.Details)
			}
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				if hasJSON && parsed.Status == "failed" {
					return result, fmt.Errorf("action failed: %s", parsed.Details)
				}
				return result, nil
			}
			lastErr = fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				return result, lastErr
			}
		}
		if attempt < retries {
			delay := time.Duration(attempt+1) * 100 * time.Millisecond
			select {
			case <-ctx.Done():
				return Result{Request: requestURL, Latency: time.Since(start)}, ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	return Result{Request: requestURL, Latency: time.Since(start)}, lastErr
}
