package actions

import (
	"context"
	"fmt"
	"log"

	orchestrator "github.com/aegis/go-services/orchestrator-adapter"
)

type KillBlockingQueryAction struct {
	Adapter orchestrator.OrchestratorAdapter
}

func NewKillBlockingQueryAction(adapter orchestrator.OrchestratorAdapter) *KillBlockingQueryAction {
	return &KillBlockingQueryAction{Adapter: adapter}
}

func (a *KillBlockingQueryAction) Name() string { return "kill_blocking_query" }

func (a *KillBlockingQueryAction) Execute(ctx context.Context, targetNode string, params map[string]string) error {
	if a.Adapter == nil {
		return fmt.Errorf("kill_blocking_query is %w: no database-management adapter is configured for %q", orchestrator.ErrUnsupportedAction, targetNode)
	}
	queryID := ""
	if params != nil {
		queryID = params["query_id"]
		if queryID == "" {
			queryID = params["pid"]
		}
	}
	log.Printf("[action-kill_blocking_query] Initiating kill blocking query on node %s (query_id: %q)", targetNode, queryID)
	if err := a.Adapter.KillBlockingQuery(ctx, targetNode, queryID); err != nil {
		log.Printf("[action-kill_blocking_query] Adapter returned error for %s: %v", targetNode, err)
		return err
	}
	log.Printf("[action-kill_blocking_query] Node %s blocking query terminated.", targetNode)
	return nil
}
