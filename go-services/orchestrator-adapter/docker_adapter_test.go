package orchestrator

import (
	"context"
	"errors"
	"testing"
)

func TestDockerTargetName(t *testing.T) {
	tests := []struct {
		name   string
		target string
		want   string
	}{
		{name: "plain service", target: "inventory", want: "inventory"},
		{name: "namespace qualified service", target: "default/inventory", want: "inventory"},
		{name: "trimmed namespace qualified service", target: "  default/inventory  ", want: "inventory"},
		{name: "empty target", target: " ", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := dockerTargetName(tt.target); got != tt.want {
				t.Fatalf("dockerTargetName(%q) = %q, want %q", tt.target, got, tt.want)
			}
		})
	}
}

func TestAdaptersNeverSilentSuccessWithoutSimulate(t *testing.T) {
	t.Setenv("AEGIS_SIMULATE", "")
	ctx := context.Background()
	d := NewDockerAdapter()
	for _, err := range []error{
		d.RerouteTraffic(ctx, "svc", "backup"),
		d.FlushCache(ctx, "svc"),
		d.IncreasePool(ctx, "svc"),
		d.KillBlockingQuery(ctx, "svc", "1"),
		d.Failover(ctx, "svc", "standby"),
		d.CircuitBreak(ctx, "svc", true),
	} {
		if !errors.Is(err, ErrUnsupportedAction) {
			t.Fatalf("expected ErrUnsupportedAction without AEGIS_SIMULATE, got %v", err)
		}
	}

	k := NewK8sAdapter("default")
	if err := k.RestartContainer(ctx, "pod-1"); !errors.Is(err, ErrUnsupportedAction) {
		t.Fatalf("expected K8sAdapter RestartContainer ErrUnsupportedAction, got %v", err)
	}
	if err := k.ScaleService(ctx, "dep-1", 3); !errors.Is(err, ErrUnsupportedAction) {
		t.Fatalf("expected K8sAdapter ScaleService ErrUnsupportedAction, got %v", err)
	}
}

func TestAdaptersSimulateOnlyWhenExplicit(t *testing.T) {
	t.Setenv("AEGIS_SIMULATE", "true")
	ctx := context.Background()
	d := NewDockerAdapter()
	if err := d.FlushCache(ctx, "svc"); !errors.Is(err, ErrSimulated) {
		t.Fatalf("expected ErrSimulated with AEGIS_SIMULATE=true, got %v", err)
	}
	k := NewK8sAdapter("default")
	if err := k.RestartContainer(ctx, "pod-1"); !errors.Is(err, ErrSimulated) {
		t.Fatalf("expected K8sAdapter ErrSimulated with AEGIS_SIMULATE=true, got %v", err)
	}
}
