package recoveryexecutor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	orchestrator "github.com/aegis/go-services/orchestrator-adapter"
)

// DockerExecutor is an explicit opt-in compatibility executor. It is never
// selected by default and should only be enabled for deployments that
// intentionally grant the gateway access to a local Docker daemon.
type DockerExecutor struct {
	Adapter orchestrator.OrchestratorAdapter
}

func NewDockerExecutor(adapter orchestrator.OrchestratorAdapter) *DockerExecutor {
	return &DockerExecutor{Adapter: adapter}
}

func (e *DockerExecutor) Execute(ctx context.Context, action Action, node Node) (Result, error) {
	if e.Adapter == nil {
		return Result{}, fmt.Errorf("docker executor is not configured")
	}
	start := time.Now()
	var err error
	switch action.Type {
	case "RESTART":
		err = e.Adapter.RestartContainer(ctx, node.ID)
	case "SCALE_UP":
		err = e.Adapter.ScaleService(ctx, node.ID, node.Replicas+1)
	case "FLUSH_CACHE":
		err = e.Adapter.FlushCache(ctx, node.ID)
	case "INCREASE_POOL":
		err = e.Adapter.IncreasePool(ctx, node.ID)
	case "REROUTE_TRAFFIC":
		err = e.Adapter.RerouteTraffic(ctx, node.ID, action.Parameters["target_route"])
	case "KILL_BLOCKING_QUERY":
		err = e.Adapter.KillBlockingQuery(ctx, node.ID, action.Parameters["query_id"])
	case "FAILOVER":
		err = e.Adapter.Failover(ctx, node.ID, action.Parameters["target_route"])
	case "CIRCUIT_BREAK":
		enabled := !strings.EqualFold(action.Parameters["enabled"], "false")
		err = e.Adapter.CircuitBreak(ctx, node.ID, enabled)
	default:
		err = fmt.Errorf("unsupported recovery action %q", action.Type)
	}
	simulated := false
	if errors.Is(err, orchestrator.ErrSimulated) {
		simulated = true
		err = nil
	}
	return Result{Request: "docker://" + node.ID, Simulated: simulated, Latency: time.Since(start)}, err
}
