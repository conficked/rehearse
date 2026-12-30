package probe

import (
	"context"
	"testing"
	"time"

	"github.com/conficked/rehearse/internal/runner"
)

type stubRunner struct {
	stdout string
}

func (s stubRunner) Run(_ context.Context, _ runner.CommandSpec) (runner.Result, error) {
	return runner.Result{Stdout: s.stdout}, nil
}

func TestWaitForContainersNDJSON(t *testing.T) {
	ndjson := "{\"Service\":\"web\",\"State\":\"running\",\"Health\":\"healthy\"}\n{\"Service\":\"db\",\"State\":\"running\",\"Health\":\"\"}\n"
	res := WaitForContainers(context.Background(), stubRunner{stdout: ndjson}, "rehearse-verify-1", "compose.rehearse.yaml", 2*time.Second, 10*time.Millisecond)
	if !res.Passed {
		t.Fatalf("expected pass, got fail: %s", res.Detail)
	}
}

func TestWaitForContainersUnhealthyFailsFast(t *testing.T) {
	ndjson := "{\"Service\":\"web\",\"State\":\"running\",\"Health\":\"unhealthy\"}\n"
	res := WaitForContainers(context.Background(), stubRunner{stdout: ndjson}, "rehearse-verify-1", "compose.rehearse.yaml", 2*time.Second, 10*time.Millisecond)
	if res.Passed {
		t.Fatal("expected unhealthy container to fail")
	}
}
