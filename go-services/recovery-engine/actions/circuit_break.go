package actions

import (
	"context"
	"fmt"
	"log"
	"strings"

	orchestrator "github.com/aegis/go-services/orchestrator-adapter"
)

type CircuitBreakAction struct {
	Adapter orchestrator.OrchestratorAdapter
}

func NewCircuitBreakAction(adapter orchestrator.OrchestratorAdapter) *CircuitBreakAction {
	return &CircuitBreakAction{Adapter: adapter}
}

func (a *CircuitBreakAction) Name() string { return "circuit_break" }

func (a *CircuitBreakAction) Execute(ctx context.Context, targetNode string, params map[string]string) error {
	if a.Adapter == nil {
		return fmt.Errorf("circuit_break is %w: no traffic-management adapter is configured for %q", orchestrator.ErrUnsupportedAction, targetNode)
	}
	enabled := true
	if params != nil {
		if strings.EqualFold(params["enabled"], "false") || strings.EqualFold(params["state"], "closed") {
			enabled = false
		}
	}
	log.Printf("[action-circuit_break] Setting circuit breaker enabled=%v for node %s", enabled, targetNode)
	if err := a.Adapter.CircuitBreak(ctx, targetNode, enabled); err != nil {
		log.Printf("[action-circuit_break] Adapter returned error for %s: %v", targetNode, err)
		return err
	}
	log.Printf("[action-circuit_break] Node %s circuit breaker updated.", targetNode)
	return nil
}
