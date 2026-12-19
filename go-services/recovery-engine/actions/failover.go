package actions

import (
	"context"
	"fmt"
	"log"

	orchestrator "github.com/aegis/go-services/orchestrator-adapter"
)

type FailoverAction struct {
	Adapter orchestrator.OrchestratorAdapter
}

func NewFailoverAction(adapter orchestrator.OrchestratorAdapter) *FailoverAction {
	return &FailoverAction{Adapter: adapter}
}

func (a *FailoverAction) Name() string { return "failover" }

func (a *FailoverAction) Execute(ctx context.Context, targetNode string, params map[string]string) error {
	if a.Adapter == nil {
		return fmt.Errorf("failover is %w: no failover adapter is configured for %q", orchestrator.ErrUnsupportedAction, targetNode)
	}
	target := ""
	if params != nil {
		target = params["target_route"]
		if target == "" {
			target = params["target"]
		}
	}
	if target == "" {
		target = "standby"
	}
	log.Printf("[action-failover] Initiating failover for node %s to %s", targetNode, target)
	if err := a.Adapter.Failover(ctx, targetNode, target); err != nil {
		log.Printf("[action-failover] Adapter returned error for %s: %v", targetNode, err)
		return err
	}
	log.Printf("[action-failover] Node %s failed over to %s.", targetNode, target)
	return nil
}
