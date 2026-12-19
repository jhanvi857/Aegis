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

func TestAllEightActionTypes_ParametersAndErrors(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("backend error")

	t.Run("restart", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewRestartAction(a).Execute(context.Background(), "svc-1", map[string]string{"grace_period_sec": "10"}); err != nil || a.restarted != "svc-1" {
			t.Fatalf("restart failed: err=%v target=%q", err, a.restarted)
		}
		if err := NewRestartAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "svc-1", nil); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})

	t.Run("scale", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewScaleAction(a).Execute(context.Background(), "svc-2", map[string]string{"target_replicas": "6"}); err != nil || a.scaled != "svc-2" || a.replicas != 6 {
			t.Fatalf("scale failed: err=%v svc=%q replicas=%d", err, a.scaled, a.replicas)
		}
		if err := NewScaleAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "svc-2", map[string]string{"target_replicas": "3"}); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})

	t.Run("reroute_traffic", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewRerouteTrafficAction(a).Execute(context.Background(), "svc-3", map[string]string{"target_route": "canary"}); err != nil || a.rerouted != "svc-3" {
			t.Fatalf("reroute failed: err=%v svc=%q", err, a.rerouted)
		}
		if err := NewRerouteTrafficAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "svc-3", nil); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})

	t.Run("flush_cache", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewFlushCacheAction(a).Execute(context.Background(), "cache-1", nil); err != nil || a.flushed != "cache-1" {
			t.Fatalf("flush_cache failed: err=%v svc=%q", err, a.flushed)
		}
		if err := NewFlushCacheAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "cache-1", nil); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})

	t.Run("increase_pool", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewIncreasePoolAction(a).Execute(context.Background(), "db-1", nil); err != nil || a.pooled != "db-1" {
			t.Fatalf("increase_pool failed: err=%v svc=%q", err, a.pooled)
		}
		if err := NewIncreasePoolAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "db-1", nil); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})

	t.Run("kill_blocking_query", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewKillBlockingQueryAction(a).Execute(context.Background(), "db-2", map[string]string{"query_id": "991"}); err != nil || a.killedService != "db-2" || a.killedQueryID != "991" {
			t.Fatalf("kill_blocking_query failed: err=%v svc=%q qid=%q", err, a.killedService, a.killedQueryID)
		}
		if err := NewKillBlockingQueryAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "db-2", nil); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})

	t.Run("failover", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewFailoverAction(a).Execute(context.Background(), "db-3", map[string]string{"target_route": "replica-b"}); err != nil || a.failedOverSvc != "db-3" || a.failedOverTgt != "replica-b" {
			t.Fatalf("failover failed: err=%v svc=%q tgt=%q", err, a.failedOverSvc, a.failedOverTgt)
		}
		if err := NewFailoverAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "db-3", nil); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})

	t.Run("circuit_break", func(t *testing.T) {
		a := &fakeOrchestrator{}
		if err := NewCircuitBreakAction(a).Execute(context.Background(), "pay-1", map[string]string{"enabled": "false"}); err != nil || a.circuitService != "pay-1" || a.circuitEnabled {
			t.Fatalf("circuit_break failed: err=%v svc=%q enabled=%v", err, a.circuitService, a.circuitEnabled)
		}
		if err := NewCircuitBreakAction(&fakeOrchestrator{err: wantErr}).Execute(context.Background(), "pay-1", nil); !errors.Is(err, wantErr) {
			t.Fatalf("expected error propagation, got %v", err)
		}
	})
}
