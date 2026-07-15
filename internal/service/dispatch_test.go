package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/store"
)

// enrolledDevice joins one device and returns its system ID.
func enrolledDevice(t *testing.T, f *service.Fleet, machineID string) string {
	t.Helper()
	sys := joinOne(t, f,
		service.NewJoinTokenInput{TenantID: "t1"},
		domain.DeviceFacts{MachineID: machineID, Hostname: machineID, FQDN: machineID + ".ex"},
	)
	return sys.ID
}

func TestRunModule_DynamicSubset(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	ctx := context.Background()

	// Two keys: one tags devices "db", one tags "web"; devices report arch.
	dbKey, _, _ := f.CreateJoinToken(ctx, service.NewJoinTokenInput{TenantID: "t1", Region: "eu", Tags: []string{"db"}})
	webKey, _, _ := f.CreateJoinToken(ctx, service.NewJoinTokenInput{TenantID: "t1", Region: "eu", Tags: []string{"web"}})
	f.JoinWithToken(ctx, dbKey, domain.DeviceFacts{MachineID: "d1", Arch: "arm64"})
	f.JoinWithToken(ctx, dbKey, domain.DeviceFacts{MachineID: "d2", Arch: "amd64"})
	f.JoinWithToken(ctx, webKey, domain.DeviceFacts{MachineID: "w1", Arch: "arm64"})

	// Target: region eu AND tag db AND arch arm64 → only d1.
	job, err := f.RunModule(ctx, "t1", "ftp", domain.RuntimeNative, nil,
		store.SystemFilter{Region: "eu", Tags: []string{"db"}, Arch: "arm64"}, service.RunOptions{Retries: 0})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if job.Total != 1 {
		t.Fatalf("dynamic subset should match exactly 1 device, got %d", job.Total)
	}
}

func TestRunModule_FansOutOneTaskPerDevice(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	ctx := context.Background()

	enrolledDevice(t, f, "m1")
	enrolledDevice(t, f, "m2")

	job, err := f.RunModule(ctx, "t1", "ftp", domain.RuntimeNative, nil, store.SystemFilter{}, service.RunOptions{Retries: 0})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if job.Total != 2 {
		t.Fatalf("want 2 tasks, got %d", job.Total)
	}
	_, tasks, _ := f.JobStatus(ctx, "t1", job.ID)
	if len(tasks) != 2 {
		t.Fatalf("want 2 tasks, got %d", len(tasks))
	}
	if got := domain.DeriveJobStatus(job, tasks); got != domain.JobScheduled {
		t.Fatalf("fresh job should be scheduled, got %s", got)
	}
}

func TestTaskLifecycle_Success(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	ctx := context.Background()
	sysID := enrolledDevice(t, f, "m1")

	job, _ := f.RunModule(ctx, "t1", "ftp", domain.RuntimeNative, nil, store.SystemFilter{}, service.RunOptions{Retries: 2})

	// Agent claims → in_progress, attempt 1.
	claimed, err := f.ClaimTasks(ctx, "t1", sysID)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Status != domain.TaskInProgress || claimed[0].Attempt != 1 {
		t.Fatalf("bad claim: %+v", claimed)
	}
	// A second claim returns nothing (already in progress).
	if again, _ := f.ClaimTasks(ctx, "t1", sysID); len(again) != 0 {
		t.Fatalf("in-progress task should not be re-claimed, got %d", len(again))
	}
	// Report success → completed.
	if err := f.CompleteTask(ctx, "t1", claimed[0].ID, 0, "ok", ""); err != nil {
		t.Fatalf("complete: %v", err)
	}
	job, tasks, _ := f.JobStatus(ctx, "t1", job.ID)
	if tasks[0].Status != domain.TaskCompleted {
		t.Fatalf("want completed, got %s", tasks[0].Status)
	}
	if got := domain.DeriveJobStatus(job, tasks); got != domain.JobCompleted {
		t.Fatalf("job should be completed, got %s", got)
	}
}

func TestTaskLifecycle_RetryThenFail(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	ctx := context.Background()
	sysID := enrolledDevice(t, f, "m1")

	// 1 retry allowed → 2 attempts total.
	f.RunModule(ctx, "t1", "ftp", domain.RuntimeNative, nil, store.SystemFilter{}, service.RunOptions{Retries: 1})

	// Attempt 1: claim, fail → deferred (retry remains).
	c1, _ := f.ClaimTasks(ctx, "t1", sysID)
	if err := f.CompleteTask(ctx, "t1", c1[0].ID, 1, "boom", ""); err != nil {
		t.Fatalf("complete1: %v", err)
	}
	tk := getTask(t, f, "t1", c1[0].ID)
	if tk.Status != domain.TaskDeferred {
		t.Fatalf("after 1st fail want deferred, got %s", tk.Status)
	}
	if tk.NextAttemptAt == nil {
		t.Fatal("deferred task must have a next-attempt time")
	}

	// Before backoff elapses, it is not claimable.
	if c, _ := f.ClaimTasks(ctx, "t1", sysID); len(c) != 0 {
		t.Fatalf("deferred task claimed before backoff, got %d", len(c))
	}

	// Advance past the backoff → claimable again (attempt 2).
	clk.t = clk.t.Add(30 * time.Second)
	c2, _ := f.ClaimTasks(ctx, "t1", sysID)
	if len(c2) != 1 || c2[0].Attempt != 2 {
		t.Fatalf("want re-claim as attempt 2, got %+v", c2)
	}

	// Attempt 2 fails → no retries left → failed.
	if err := f.CompleteTask(ctx, "t1", c2[0].ID, 1, "boom again", ""); err != nil {
		t.Fatalf("complete2: %v", err)
	}
	tk = getTask(t, f, "t1", c2[0].ID)
	if tk.Status != domain.TaskFailed {
		t.Fatalf("after retries exhausted want failed, got %s", tk.Status)
	}
	job, tasks, _ := f.JobStatus(ctx, "t1", tk.JobID)
	if got := domain.DeriveJobStatus(job, tasks); got != domain.JobFailed {
		t.Fatalf("job should be failed, got %s", got)
	}
}

func TestCancelJob(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	ctx := context.Background()
	sysID := enrolledDevice(t, f, "m1")

	job, _ := f.RunModule(ctx, "t1", "ftp", domain.RuntimeNative, nil, store.SystemFilter{}, service.RunOptions{Retries: 0})
	c, _ := f.ClaimTasks(ctx, "t1", sysID) // in_progress

	if _, err := f.CancelJob(ctx, "t1", job.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	tk := getTask(t, f, "t1", c[0].ID)
	if tk.Status != domain.TaskCanceled {
		t.Fatalf("want canceled, got %s", tk.Status)
	}
	// A late result for a canceled task is ignored (stays canceled).
	if err := f.CompleteTask(ctx, "t1", c[0].ID, 0, "late", ""); err != nil {
		t.Fatalf("late complete: %v", err)
	}
	tk = getTask(t, f, "t1", c[0].ID)
	if tk.Status != domain.TaskCanceled {
		t.Fatalf("late result should not override cancel, got %s", tk.Status)
	}
	job, tasks, _ := f.JobStatus(ctx, "t1", job.ID)
	if got := domain.DeriveJobStatus(job, tasks); got != domain.JobCanceled {
		t.Fatalf("job should be canceled, got %s", got)
	}
}

func getTask(t *testing.T, f *service.Fleet, tenantID, taskID string) *domain.Task {
	t.Helper()
	tk, err := f.GetTaskForAgent(context.Background(), tenantID, mustTaskSystem(t, f, tenantID, taskID), taskID)
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	return tk
}

// mustTaskSystem finds a task's system id via its job listing (tests need it to
// call the system-scoped getter).
func mustTaskSystem(t *testing.T, f *service.Fleet, tenantID, taskID string) string {
	t.Helper()
	// Tasks in these tests belong to single-device jobs; scan all jobs' tasks.
	jobs, _ := f.ListJobs(context.Background(), tenantID)
	for _, j := range jobs {
		_, tasks, _ := f.JobStatus(context.Background(), tenantID, j.ID)
		for _, tk := range tasks {
			if tk.ID == taskID {
				return tk.SystemID
			}
		}
	}
	t.Fatalf("task %s not found", taskID)
	return ""
}
