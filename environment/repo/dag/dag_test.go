package dag

import "testing"

func TestReadyNoDependencies(t *testing.T) {
	if !Ready(nil) || !Ready([]Status{}) {
		t.Fatal("task without dependencies must be ready")
	}
}

func TestReadyAllSucceeded(t *testing.T) {
	if !Ready([]Status{StatusSucceeded, StatusSucceeded}) {
		t.Fatal("all-succeeded dependencies must be ready")
	}
}

func TestReadyWithPendingDependencyBlocks(t *testing.T) {
	if Ready([]Status{StatusSucceeded, StatusPending}) {
		t.Fatal("pending dependency must block readiness")
	}
}

func TestReadyWithRunningDependencyBlocks(t *testing.T) {
	if Ready([]Status{StatusSucceeded, StatusRunning}) {
		t.Fatal("running dependency must block readiness")
	}
}

func TestReadyWithFailedDependencyBlocks(t *testing.T) {
	if Ready([]Status{StatusSucceeded, StatusFailed}) {
		t.Fatal("failed dependency must block readiness")
	}
}

func TestReadyWithRetryingDependencyBlocks(t *testing.T) {
	if Ready([]Status{StatusSucceeded, StatusRetrying}) {
		t.Fatal("retrying dependency must block readiness")
	}
}

func TestReadyTwoSucceededDependencies(t *testing.T) {
	if !Ready([]Status{StatusSucceeded, StatusSucceeded, StatusSucceeded}) {
		t.Fatal("three succeeded dependencies must be ready")
	}
}

func TestReadyTwoDependenciesOneNotSucceededBlocks(t *testing.T) {
	if Ready([]Status{StatusSucceeded, StatusPending, StatusSucceeded}) {
		t.Fatal("one pending dependency must block readiness")
	}
}

func TestShouldSkipNoDependencies(t *testing.T) {
	if ShouldSkip(nil) || ShouldSkip([]Status{}) {
		t.Fatal("task without dependencies must not be skipped")
	}
}

func TestShouldSkipAllSucceededDependencies(t *testing.T) {
	if ShouldSkip([]Status{StatusSucceeded, StatusSucceeded}) {
		t.Fatal("succeeded dependencies must not skip a task")
	}
}

func TestReadyDoesNotMutateInputSlice(t *testing.T) {
	deps := []Status{StatusPending, StatusSucceeded}
	_ = Ready(deps)
	if deps[0] != StatusPending || deps[1] != StatusSucceeded {
		t.Fatalf("Ready mutated its input: %v", deps)
	}
}

func TestStatusStringValuesStable(t *testing.T) {
	want := map[Status]string{
		StatusPending: "pending", StatusReady: "ready", StatusRunning: "running", StatusRetrying: "retrying",
		StatusSucceeded: "succeeded", StatusFailed: "failed", StatusSkipped: "skipped",
	}
	for s, v := range want {
		if string(s) != v {
			t.Fatalf("status %v = %q, want %q", s, s, v)
		}
	}
}
