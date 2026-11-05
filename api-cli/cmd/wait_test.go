package cmd

import (
	"context"
	"errors"
	"testing"
	"time"

	"mineru-cli/internal/backend"
)

type blockingStatusBackend struct {
	backend.Backend
	waitInRequest bool
}

func (b blockingStatusBackend) Status(ctx context.Context, jobID string) (backend.JobStatus, error) {
	if b.waitInRequest {
		<-ctx.Done()
		return backend.JobStatus{}, ctx.Err()
	}
	return backend.JobStatus{State: backend.StateRunning}, nil
}

func TestPollTimeoutCancelsRequestAndInterval(t *testing.T) {
	for _, inRequest := range []bool{false, true} {
		start := time.Now()
		_, err := pollForTerminal(context.Background(), blockingStatusBackend{waitInRequest: inRequest}, "task", 30*time.Millisecond, time.Hour)
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
			t.Fatalf("inRequest=%v duration=%s err=%v", inRequest, time.Since(start), err)
		}
	}
}
