package actions

import (
	"context"
	"errors"
	"testing"

	orchestrator "github.com/aegis/go-services/orchestrator-adapter"
)

type fakeOrchestrator struct {
	restarted      string
	scaled         string
	rerouted       string
	flushed        string
	pooled         string
	killedService  string
	killedQueryID  string
	failedOverSvc  string
	failedOverTgt  string
	circuitService string
	circuitEnabled bool
	replicas       int
	err            error
}

func (f *fakeOrchestrator) RestartContainer(_ context.Context, target string) error {
	f.restarted = target
	return f.err
}
func (f *fakeOrchestrator) ScaleService(_ context.Context, service string, replicas int) error {
	f.scaled, f.replicas = service, replicas
	return f.err
}
func (f *fakeOrchestrator) RerouteTraffic(_ context.Context, service string, target string) error {
	f.rerouted = service
	return f.err
}
func (f *fakeOrchestrator) FlushCache(_ context.Context, service string) error {
	f.flushed = service
	return f.err
}
func (f *fakeOrchestrator) IncreasePool(_ context.Context, service string) error {
	f.pooled = service
	return f.err
}
func (f *fakeOrchestrator) KillBlockingQuery(_ context.Context, service string, queryID string) error {
	f.killedService, f.killedQueryID = service, queryID
	return f.err
}
func (f *fakeOrchestrator) Failover(_ context.Context, service string, target string) error {
	f.failedOverSvc, f.failedOverTgt = service, target
	return f.err
}
func (f *fakeOrchestrator) CircuitBreak(_ context.Context, service string, enabled bool) error {
	f.circuitService, f.circuitEnabled = service, enabled
	return f.err
}

func TestRestartRequiresWorkingAdapter(t *testing.T) {
	t.Parallel()
	if err := NewRestartAction(nil).Execute(context.Background(), "worker", nil); err == nil {
		t.Fatal("nil adapter must not report a successful restart")
	}
	wantErr := errors.New("adapter unavailable")
	adapter := &fakeOrchestrator{err: wantErr}
	if err := NewRestartAction(adapter).Execute(context.Background(), "worker", nil); !errors.Is(err, wantErr) {
		t.Fatalf("expected adapter error, got %v", err)
	}
}

func TestScaleRequiresExplicitBoundedReplicaTarget(t *testing.T) {
	t.Parallel()
	adapter := &fakeOrchestrator{}
	action := NewScaleAction(adapter)
	for _, params := range []map[string]string{nil, {"target_replicas": "0"}, {"target_replicas": "51"}} {
		if err := action.Execute(context.Background(), "worker", params); err == nil {
			t.Fatalf("expected invalid scale target to fail: %#v", params)
		}
	}
	if adapter.scaled != "" {
		t.Fatal("invalid scale request reached adapter")
	}
	if err := action.Execute(context.Background(), "worker", map[string]string{"target_replicas": "4"}); err != nil {
		t.Fatalf("valid adapter scale failed: %v", err)
	}
	if adapter.scaled != "worker" || adapter.replicas != 4 {
		t.Fatalf("unexpected adapter request: %q %d", adapter.scaled, adapter.replicas)
	}
}

func TestUnintegratedActionsFailClosed(t *testing.T) {
	t.Parallel()
	for _, action := range []RecoveryAction{
		&RerouteTrafficAction{},
		&FlushCacheAction{},
		&IncreasePoolAction{},
		&KillBlockingQueryAction{},
		&FailoverAction{},
		&CircuitBreakAction{},
	} {
		err := action.Execute(context.Background(), "worker", nil)
		if err == nil {
			t.Errorf("%s must not report success without an integration", action.Name())
		}
		if !errors.Is(err, orchestrator.ErrUnsupportedAction) && action.Name() != "reroute_traffic" && action.Name() != "flush_cache" && action.Name() != "increase_pool" {
			t.Errorf("%s expected ErrUnsupportedAction, got %v", action.Name(), err)
		}
	}
}

func TestDockerAdapterUnsupportedActions(t *testing.T) {
	t.Parallel()
	adapter := orchestrator.NewDockerAdapter()
	for _, action := range []RecoveryAction{
		NewKillBlockingQueryAction(adapter),
		NewFailoverAction(adapter),
		NewCircuitBreakAction(adapter),
	} {
		err := action.Execute(context.Background(), "worker", nil)
		if !errors.Is(err, orchestrator.ErrUnsupportedAction) {
			t.Errorf("%s with DockerAdapter expected ErrUnsupportedAction, got %v", action.Name(), err)
		}
	}
}

func TestIntegratedActionsSucceed(t *testing.T) {
	t.Parallel()
	adapter := &fakeOrchestrator{}
	for _, action := range []RecoveryAction{
		NewRerouteTrafficAction(adapter),
		NewFlushCacheAction(adapter),
		NewIncreasePoolAction(adapter),
		NewKillBlockingQueryAction(adapter),
		NewFailoverAction(adapter),
		NewCircuitBreakAction(adapter),
	} {
		if err := action.Execute(context.Background(), "worker", nil); err != nil {
			t.Errorf("%s failed with valid adapter: %v", action.Name(), err)
		}
	}
	if adapter.killedService != "worker" || adapter.failedOverSvc != "worker" || adapter.failedOverTgt != "standby" || adapter.circuitService != "worker" || !adapter.circuitEnabled {
		t.Fatalf("unexpected adapter state: %+v", adapter)
	}
}
