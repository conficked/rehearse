package probe

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/conficked/rehearse/internal/adapter"
	"github.com/conficked/rehearse/internal/config"
	"github.com/conficked/rehearse/internal/runner"
)

// Result captures the outcome of a single verification probe.
type Result struct {
	Name     string        `json:"name"`
	Passed   bool          `json:"passed"`
	Detail   string        `json:"detail"`
	Duration time.Duration `json:"duration_ns"`
}

type composePSRow struct {
	Name    string `json:"Name"`
	Service string `json:"Service"`
	State   string `json:"State"`
	Health  string `json:"Health"`
	Status  string `json:"Status"`
}

// WaitForContainers polls docker compose ps --format json until every
// container in the isolated project is running (and healthy if it defines a
// healthcheck), or until timeout expires.
func WaitForContainers(ctx context.Context, r runner.Runner, projectName, composeFile string, timeout, interval time.Duration) Result {
	start := time.Now()
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	if interval <= 0 {
		interval = 2 * time.Second
	}

	deadline := time.Now().Add(timeout)
	var lastDetail string

	for {
		res, err := r.Run(ctx, runner.CommandSpec{
			Name: "docker",
			Args: []string{"compose", "-p", projectName, "-f", composeFile, "ps", "--format", "json"},
		})
		if err != nil {
			lastDetail = fmt.Sprintf("docker compose ps error: %v (%s)", err, strings.TrimSpace(res.Stderr))
		} else {
			rows, parseErr := parseComposePS(res.Stdout)
			if parseErr != nil {
				lastDetail = fmt.Sprintf("parse compose ps output: %v", parseErr)
			} else if len(rows) == 0 {
				lastDetail = "no containers reported by docker compose ps"
			} else {
				ok, failed, detail := evaluateRows(rows)
				lastDetail = detail
				if ok {
					return Result{
						Name:     "containers",
						Passed:   true,
						Detail:   detail,
						Duration: time.Since(start),
					}
				}
				if failed {
					return Result{
						Name:     "containers",
						Passed:   false,
						Detail:   detail,
						Duration: time.Since(start),
					}
				}
			}
		}

		if time.Now().After(deadline) || ctx.Err() != nil {
			return Result{
				Name:     "containers",
				Passed:   false,
				Detail:   "timed out waiting for containers: " + lastDetail,
				Duration: time.Since(start),
			}
		}

		select {
		case <-ctx.Done():
			return Result{
				Name:     "containers",
				Passed:   false,
				Detail:   "cancelled: " + lastDetail,
				Duration: time.Since(start),
			}
		case <-time.After(interval):
		}
	}
}

func parseComposePS(out string) ([]composePSRow, error) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var rows []composePSRow
		if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
			return nil, err
		}
		return rows, nil
	}
	var rows []composePSRow
	sc := bufio.NewScanner(strings.NewReader(trimmed))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row composePSRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, sc.Err()
}

func evaluateRows(rows []composePSRow) (allReady bool, terminalFailure bool, detail string) {
	ready := 0
	var statuses []string
	for _, row := range rows {
		state := strings.ToLower(strings.TrimSpace(row.State))
		health := strings.ToLower(strings.TrimSpace(row.Health))
		name := row.Service
		if name == "" {
			name = row.Name
		}
		statuses = append(statuses, fmt.Sprintf("%s=%s(%s)", name, state, health))

		if state == "exited" || state == "dead" || health == "unhealthy" {
			return false, true, fmt.Sprintf("container %s failed: state=%s health=%s", name, state, health)
		}
		if state == "running" && (health == "" || health == "healthy") {
			ready++
		}
	}
	if ready == len(rows) {
		return true, false, fmt.Sprintf("%d/%d services ready (%s)", ready, len(rows), strings.Join(statuses, ", "))
	}
	return false, false, fmt.Sprintf("%d/%d services ready (%s)", ready, len(rows), strings.Join(statuses, ", "))
}

// RunCustom runs user-configured probes from rehearse.yaml against the isolated stack.
func RunCustom(ctx context.Context, r runner.Runner, projectName, composeFile string, probes []config.ProbeConfig) []Result {
	var results []Result
	for _, p := range probes {
		start := time.Now()
		switch strings.ToLower(p.Type) {
		case "command":
			args := append([]string{"compose", "-p", projectName, "-f", composeFile, "exec", "-T", p.Service}, p.Command...)
			res, err := r.Run(ctx, runner.CommandSpec{Name: "docker", Args: args})
			results = append(results, Result{
				Name:     fmt.Sprintf("command:%s", p.Service),
				Passed:   err == nil,
				Detail:   pickDetail(err, res.Stdout, res.Stderr),
				Duration: time.Since(start),
			})
		case "http":
			cmd := []string{"sh", "-c", fmt.Sprintf("curl -fsS %s || wget -qO- %s", p.Target, p.Target)}
			args := append([]string{"compose", "-p", projectName, "-f", composeFile, "exec", "-T", p.Service}, cmd...)
			res, err := r.Run(ctx, runner.CommandSpec{Name: "docker", Args: args})
			results = append(results, Result{
				Name:     fmt.Sprintf("http:%s", p.Target),
				Passed:   err == nil,
				Detail:   pickDetail(err, res.Stdout, res.Stderr),
				Duration: time.Since(start),
			})
		case "tcp":
			cmd := []string{"sh", "-c", fmt.Sprintf("nc -z %s", strings.ReplaceAll(p.Target, ":", " "))}
			args := append([]string{"compose", "-p", projectName, "-f", composeFile, "exec", "-T", p.Service}, cmd...)
			res, err := r.Run(ctx, runner.CommandSpec{Name: "docker", Args: args})
			results = append(results, Result{
				Name:     fmt.Sprintf("tcp:%s", p.Target),
				Passed:   err == nil,
				Detail:   pickDetail(err, res.Stdout, res.Stderr),
				Duration: time.Since(start),
			})
		case "sqlite":
			err := adapter.VerifySQLite(ctx, p.Target)
			detail := "PRAGMA integrity_check: ok"
			if err != nil {
				detail = err.Error()
			}
			results = append(results, Result{
				Name:     fmt.Sprintf("sqlite:%s", p.Target),
				Passed:   err == nil,
				Detail:   detail,
				Duration: time.Since(start),
			})
		}
	}
	return results
}

// FetchLogs collects recent container logs from an isolated project.
func FetchLogs(ctx context.Context, r runner.Runner, projectName, composeFile string) string {
	res, err := r.Run(ctx, runner.CommandSpec{
		Name: "docker",
		Args: []string{"compose", "-p", projectName, "-f", composeFile, "logs", "--tail", "50", "--no-color"},
	})
	if err != nil && res.Stdout == "" {
		return strings.TrimSpace(res.Stderr)
	}
	return strings.TrimSpace(res.Stdout)
}

func pickDetail(err error, stdout, stderr string) string {
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = err.Error()
		}
		return msg
	}
	out := strings.TrimSpace(stdout)
	if len(out) > 160 {
		out = out[:160] + "..."
	}
	if out == "" {
		return "ok"
	}
	return out
}
