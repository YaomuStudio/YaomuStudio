package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

// markRunStatusAndSeedFailedTask 把最新 Run 置为 FAILED/PARTIAL，并造一个
// 可重试的失败节点任务。
func markRunStatusAndSeedFailedTask(t *testing.T, env *exportTestEnv, project domain.Project, run domain.WorkflowRun, target domain.RunStatus) (domain.WorkflowRun, domain.Task) {
	t.Helper()
	ctx := context.Background()
	current, err := env.store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	// PARTIAL 不能由 QUEUED 直达，统一经 RUNNING 收敛；FAILED 也走同一路径。
	if current.Status == domain.RunStatusQueued {
		current, err = env.store.UpdateRunStatus(ctx, current.ID, domain.RunStatusRunning, current.StateVersion, time.Now().UTC())
		if err != nil {
			t.Fatalf("mark run running: %v", err)
		}
	}
	marked, err := env.store.UpdateRunStatus(ctx, current.ID, target, current.StateVersion, time.Now().UTC())
	if err != nil {
		t.Fatalf("mark run %s: %v", target, err)
	}
	now := time.Now().UTC()
	task := domain.Task{
		ID:        store.NewID("task"),
		ProjectID: project.ID,
		RunID:     marked.ID,
		Kind:      domain.TaskKindNode,
		Status:    domain.TaskStatusFailed,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := env.store.CreateTask(ctx, task); err != nil {
		t.Fatalf("create failed task: %v", err)
	}
	return marked, task
}

// TestRetryProjectReopensFailedRun 验证失败 Run 被重开为 RUNNING，且只把失败任务重新排队。
func TestRetryProjectReopensFailedRun(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	project := env.seedProject("retry-project")
	run := env.seedRun(project.ID)
	_, failedTask := markRunStatusAndSeedFailedTask(t, env, project, run, domain.RunStatusFailed)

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

// TestRetryProjectReopensPartialRun 验证 PARTIAL 也能原地重试：只补齐失败任务，
// 已完成节点不被改动，重开后可再次收敛。
func TestRetryProjectReopensPartialRun(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	project := env.seedProject("retry-partial")
	run := env.seedRun(project.ID)
	_, failedTask := markRunStatusAndSeedFailedTask(t, env, project, run, domain.RunStatusPartial)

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

// TestRetryProjectRetriesInterruptedTask 验证重启中断（INTERRUPTED）任务也能被
// 项目级重试重新排队，而不是按“没有失败任务”拒绝。
func TestRetryProjectRetriesInterruptedTask(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	project := env.seedProject("retry-interrupted")
	run := env.seedRun(project.ID)
	_, task := markRunStatusAndSeedFailedTask(t, env, project, run, domain.RunStatusPartial)
	if _, err := env.store.DB().ExecContext(ctx,
		`UPDATE tasks SET status = 'INTERRUPTED', state_version = state_version + 1 WHERE id = ?`,
		task.ID); err != nil {
		t.Fatalf("mark task interrupted: %v", err)
	}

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
	queued, err := env.store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("reload task: %v", err)
	}
	if queued.Status != domain.TaskStatusQueued {
		t.Fatalf("retried task status = %s, want QUEUED", queued.Status)
	}
}

// TestRetryProjectRejectsNonRetryableRun 只有 FAILED/PARTIAL 可一键重试；
// SUCCEEDED/CANCELED 明确拒绝。
func TestRetryProjectRejectsNonRetryableRun(t *testing.T) {
	cases := []struct {
		name   string
		first  domain.RunStatus
		second domain.RunStatus
	}{
		{name: "succeeded", first: domain.RunStatusRunning, second: domain.RunStatusSucceeded},
		{name: "canceled", first: domain.RunStatusQueued, second: domain.RunStatusCanceled},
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
			first := current
			if tc.first != current.Status {
				first, err = env.store.UpdateRunStatus(ctx, current.ID, tc.first, current.StateVersion, time.Now().UTC())
				if err != nil {
					t.Fatalf("set %s: %v", tc.first, err)
				}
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
