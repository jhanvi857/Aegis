package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// ErrUnsupportedAction indicates that an orchestrator adapter cannot execute
// the requested recovery action (e.g. missing database or mesh control).
var ErrUnsupportedAction = errors.New("unsupported")

// ErrSimulated indicates an action was simulated because AEGIS_SIMULATE=true.
var ErrSimulated = errors.New("simulated")

func isSimulateEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("AEGIS_SIMULATE")), "true")
}

type OrchestratorAdapter interface {
	RestartContainer(ctx context.Context, containerName string) error
	ScaleService(ctx context.Context, serviceName string, replicas int) error
	RerouteTraffic(ctx context.Context, serviceName string, target string) error
	FlushCache(ctx context.Context, serviceName string) error
	IncreasePool(ctx context.Context, serviceName string) error
	KillBlockingQuery(ctx context.Context, serviceName string, queryID string) error
	Failover(ctx context.Context, serviceName string, target string) error
	CircuitBreak(ctx context.Context, serviceName string, enabled bool) error
}

type DockerAdapter struct{}

func NewDockerAdapter() *DockerAdapter {
	return &DockerAdapter{}
}

func dockerTargetName(target string) string {
	target = strings.TrimSpace(target)
	if slash := strings.LastIndex(target, "/"); slash >= 0 {
		return target[slash+1:]
	}
	return target
}

// resolveContainerName finds the Docker container corresponding to a service ID.
func (d *DockerAdapter) resolveContainerName(ctx context.Context, target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	// Registry bindings commonly use namespace/service notation. Docker
	// container names use the service portion, so try that before discovery.
	targetName := dockerTargetName(target)

	// 1. Direct inspect check
	cmd := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{.Name}}", target)
	if out, err := cmd.Output(); err == nil {
		clean := strings.Trim(strings.TrimSpace(string(out)), "/")
		if clean != "" {
			return clean
		}
	}
	if targetName != target {
		cmd = exec.CommandContext(ctx, "docker", "inspect", "--format", "{{.Name}}", targetName)
		if out, err := cmd.Output(); err == nil {
			clean := strings.Trim(strings.TrimSpace(string(out)), "/")
			if clean != "" {
				return clean
			}
		}
	}

	// 2. Discover via all Docker containers, including stopped containers.
	// A restart action can legitimately recover a container that exited.
	psCmd := exec.CommandContext(ctx, "docker", "ps", "-a", "--format", "{{.Names}}")
	out, err := psCmd.Output()
	if err == nil {
		lines := strings.Split(string(out), "\n")
		// Exact or contains match
		for _, line := range lines {
			cName := strings.TrimSpace(line)
			if cName == "" {
				continue
			}
			lowerC := strings.ToLower(cName)
			lowerT := strings.ToLower(targetName)
			if strings.EqualFold(cName, target) || strings.EqualFold(cName, targetName) ||
				strings.HasSuffix(lowerC, "-"+lowerT) || strings.HasPrefix(lowerC, lowerT+"-") {
				return cName
			}
		}
		for _, line := range lines {
			cName := strings.TrimSpace(line)
			if cName != "" && strings.Contains(strings.ToLower(cName), strings.ToLower(targetName)) {
				return cName
			}
		}
	}

	return targetName
}

func (d *DockerAdapter) RestartContainer(ctx context.Context, containerName string) error {
	resolved := d.resolveContainerName(ctx, containerName)
	if resolved == "" {
		resolved = containerName
	}

	log.Printf("[docker-adapter] Executing real restart for container: %s (target: %s)", resolved, containerName)

	if isSimulateEnabled() {
		log.Printf("[docker-adapter] AEGIS_SIMULATE=true: simulated restart for %s", resolved)
		return fmt.Errorf("%w: restart simulated for %s", ErrSimulated, resolved)
	}

	if _, err := exec.LookPath("docker"); err != nil {
		return fmt.Errorf("%w: docker CLI not found in PATH for %s", ErrUnsupportedAction, resolved)
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "docker", "restart", resolved)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		if strings.Contains(errMsg, "Cannot connect to the Docker daemon") ||
			strings.Contains(errMsg, "executable file not found") ||
			strings.Contains(errMsg, "Is the docker daemon running") {
			return fmt.Errorf("%w: docker daemon unreachable for %s: %s", ErrUnsupportedAction, resolved, errMsg)
		}
		log.Printf("[docker-adapter] Error restarting container %s: %s", resolved, errMsg)
		return fmt.Errorf("docker restart failed for %s: %s", resolved, errMsg)
	}

	log.Printf("[docker-adapter] Successfully restarted container %s: %s", resolved, strings.TrimSpace(stdout.String()))
	return nil
}

func (d *DockerAdapter) ScaleService(ctx context.Context, serviceName string, replicas int) error {
	log.Printf("[docker-adapter] Scaling service %s to %d replicas", serviceName, replicas)

	if isSimulateEnabled() {
		log.Printf("[docker-adapter] AEGIS_SIMULATE=true: simulated scale for %s to %d", serviceName, replicas)
		return fmt.Errorf("%w: scale simulated for %s", ErrSimulated, serviceName)
	}

	if _, err := exec.LookPath("docker"); err != nil {
		return fmt.Errorf("%w: docker CLI not found in PATH for %s", ErrUnsupportedAction, serviceName)
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	scaleArg := fmt.Sprintf("%s=%d", serviceName, replicas)
	cmd := exec.CommandContext(cmdCtx, "docker", "compose", "up", "-d", "--scale", scaleArg, "--no-recreate")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		if strings.Contains(errMsg, "Cannot connect to the Docker daemon") ||
			strings.Contains(errMsg, "executable file not found") ||
			strings.Contains(errMsg, "Is the docker daemon running") {
			return fmt.Errorf("%w: docker daemon unreachable for %s: %s", ErrUnsupportedAction, serviceName, errMsg)
		}
		log.Printf("[docker-adapter] Error scaling service %s: %s", serviceName, errMsg)
		return fmt.Errorf("docker scale failed for %s: %s", serviceName, errMsg)
	}
	log.Printf("[docker-adapter] Scale output: %s", strings.TrimSpace(stdout.String()))
	return nil
}

func (d *DockerAdapter) RerouteTraffic(_ context.Context, serviceName string, target string) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: reroute_traffic simulated for %s to %q", ErrSimulated, serviceName, target)
	}
	return fmt.Errorf("%w: docker adapter cannot reroute traffic for %q", ErrUnsupportedAction, serviceName)
}

func (d *DockerAdapter) FlushCache(_ context.Context, serviceName string) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: flush_cache simulated for %s", ErrSimulated, serviceName)
	}
	return fmt.Errorf("%w: docker adapter cannot flush cache for %q", ErrUnsupportedAction, serviceName)
}

func (d *DockerAdapter) IncreasePool(_ context.Context, serviceName string) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: increase_pool simulated for %s", ErrSimulated, serviceName)
	}
	return fmt.Errorf("%w: docker adapter cannot resize connection pool for %q", ErrUnsupportedAction, serviceName)
}

func (d *DockerAdapter) KillBlockingQuery(_ context.Context, serviceName string, _ string) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: kill_blocking_query simulated for %s", ErrSimulated, serviceName)
	}
	return fmt.Errorf("%w: docker adapter has no database access to kill blocking query on %q", ErrUnsupportedAction, serviceName)
}

func (d *DockerAdapter) Failover(_ context.Context, serviceName string, _ string) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: failover simulated for %s", ErrSimulated, serviceName)
	}
	return fmt.Errorf("%w: docker adapter cannot perform failover for %q", ErrUnsupportedAction, serviceName)
}

func (d *DockerAdapter) CircuitBreak(_ context.Context, serviceName string, _ bool) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: circuit_break simulated for %s", ErrSimulated, serviceName)
	}
	return fmt.Errorf("%w: docker adapter cannot toggle circuit breaker for %q", ErrUnsupportedAction, serviceName)
}
