package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

// markRunFailedAndSeedFailedTask 把最新 Run 置为 FAILED，并造一个可重试的失败节点任务。
func markRunFailedAndSeedFailedTask(t *testing.T, env *exportTestEnv, project domain.Project, run domain.WorkflowRun) (domain.WorkflowRun, domain.Task) {
	t.Helper()
	ctx := context.Background()
	current, err := env.store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	failed, err := env.store.UpdateRunStatus(ctx, current.ID, domain.RunStatusFailed, current.StateVersion, time.Now().UTC())
	if err != nil {
		t.Fatalf("mark run failed: %v", err)
	}
	now := time.Now().UTC()
	task := domain.Task{
		ID:        store.NewID("task"),
		ProjectID: project.ID,
		RunID:     failed.ID,
		Kind:      domain.TaskKindNode,
		Status:    domain.TaskStatusFailed,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := env.store.CreateTask(ctx, task); err != nil {
		t.Fatalf("create failed task: %v", err)
	}
	return failed, task
}

// TestRetryProjectReopensFailedRun 验证失败 Run 被重开为 RUNNING，且只把失败任务重新排队。
func TestRetryProjectReopensFailedRun(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	project := env.seedProject("retry-project")
	run := env.seedRun(project.ID)
	_, failedTask := markRunFailedAndSeedFailedTask(t, env, project, run)

	resp, err := env.svc.RetryProject(ctx, Idem{}, string(project.ID))
	if err != nil {
		t.Fatalf("RetryProject: %v", err)
	}
	retried, ok := resp.Body.(domain.WorkflowRun)
	if !ok {
		t.Fatalf("resp.Body type = %T, want domain.WorkflowRun", resp.Body)
	}
	if retried.Status != domain.RunStatusRunning {
		t.Fatalf("retried run status = %s, want RUNNING", retried.Status)
	}
	queued, err := env.store.GetTask(ctx, failedTask.ID)
	if err != nil {
		t.Fatalf("reload task: %v", err)
	}
	if queued.Status != domain.TaskStatusQueued {
		t.Fatalf("retried task status = %s, want QUEUED", queued.Status)
	}
}

// TestRetryProjectRejectsNonFailedRun 只有 FAILED 可一键重试，SUCCEEDED/PARTIAL 明确拒绝。
func TestRetryProjectRejectsNonFailedRun(t *testing.T) {
	cases := []struct {
		name   string
		first  domain.RunStatus
		second domain.RunStatus
	}{
		{name: "succeeded", first: domain.RunStatusRunning, second: domain.RunStatusSucceeded},
		{name: "partial", first: domain.RunStatusRunning, second: domain.RunStatusPartial},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newExportTestEnv(t)
			ctx := context.Background()
			project := env.seedProject("retry-" + tc.name)
			run := env.seedRun(project.ID)

			current, err := env.store.GetWorkflowRun(ctx, run.ID)
			if err != nil {
				t.Fatalf("reload run: %v", err)
			}
			first, err := env.store.UpdateRunStatus(ctx, current.ID, tc.first, current.StateVersion, time.Now().UTC())
			if err != nil {
				t.Fatalf("set %s: %v", tc.first, err)
			}
			if _, err := env.store.UpdateRunStatus(ctx, current.ID, tc.second, first.StateVersion, time.Now().UTC()); err != nil {
				t.Fatalf("set %s: %v", tc.second, err)
			}
			assertRevisionConflict(t, mustRetryProject(t, env, project))
		})
	}
}

// TestRetryProjectRejectsFailedRunWithoutFailedTask FAILED 但没有可重试失败任务时拒绝（不盲目重开）。
func TestRetryProjectRejectsFailedRunWithoutFailedTask(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	project := env.seedProject("retry-empty")
	run := env.seedRun(project.ID)

	current, err := env.store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	if _, err := env.store.UpdateRunStatus(ctx, current.ID, domain.RunStatusFailed, current.StateVersion, time.Now().UTC()); err != nil {
		t.Fatalf("mark run failed: %v", err)
	}
	assertRevisionConflict(t, mustRetryProject(t, env, project))
}

func mustRetryProject(t *testing.T, env *exportTestEnv, project domain.Project) error {
	t.Helper()
	_, err := env.svc.RetryProject(context.Background(), Idem{}, string(project.ID))
	return err
}

func assertRevisionConflict(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected REVISION_CONFLICT, got nil")
	}
	var domainErr *domain.Error
	if !errors.As(err, &domainErr) || domainErr.Code != domain.ErrorCodeRevisionConflict {
		t.Fatalf("error = %v, want REVISION_CONFLICT", err)
	}
}
