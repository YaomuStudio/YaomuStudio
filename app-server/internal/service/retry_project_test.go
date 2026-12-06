package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
)

// TestRetryProjectReopensFailedRun 验证失败 Run 会被重开为 RUNNING（只重派失败节点，
// 不整条重建），已完成节点保留。
func TestRetryProjectReopensFailedRun(t *testing.T) {
	env := newExportTestEnv(t)
	project := env.seedProject("retry-project")
	run := env.seedRun(project.ID)
	current, err := env.store.GetWorkflowRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	if _, err := env.store.UpdateRunStatus(context.Background(), current.ID, domain.RunStatusFailed, current.StateVersion, time.Now().UTC()); err != nil {
		t.Fatalf("mark run failed: %v", err)
	}

	resp, err := env.svc.RetryProject(context.Background(), Idem{}, string(project.ID))
	if err != nil {
		t.Fatalf("RetryProject: %v", err)
	}
	retried, ok := resp.Body.(domain.WorkflowRun)
	if !ok {
		t.Fatalf("resp.Body type = %T, want domain.WorkflowRun", resp.Body)
	}
	if retried.ID != run.ID {
		t.Fatalf("retried run id = %s, want %s", retried.ID, run.ID)
	}
	if retried.Status != domain.RunStatusRunning {
		t.Fatalf("retried run status = %s, want RUNNING", retried.Status)
	}
}

// TestRetryProjectRejectsSucceededRun 成功 Run 不在可重试范围，应返回冲突。
func TestRetryProjectRejectsSucceededRun(t *testing.T) {
	env := newExportTestEnv(t)
	project := env.seedProject("retry-done")
	run := env.seedRun(project.ID)
	current, err := env.store.GetWorkflowRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}

	running, err := env.store.UpdateRunStatus(context.Background(), current.ID, domain.RunStatusRunning, current.StateVersion, time.Now().UTC())
	if err != nil {
		t.Fatalf("mark running: %v", err)
	}
	if _, err := env.store.UpdateRunStatus(context.Background(), run.ID, domain.RunStatusSucceeded, running.StateVersion, time.Now().UTC()); err != nil {
		t.Fatalf("mark succeeded: %v", err)
	}

	if _, err := env.svc.RetryProject(context.Background(), Idem{}, string(project.ID)); err == nil {
		t.Fatal("RetryProject on succeeded run should conflict")
	} else {
		var domainErr *domain.Error
		if !errors.As(err, &domainErr) || domainErr.Code != domain.ErrorCodeRevisionConflict {
			t.Fatalf("RetryProject error = %v, want REVISION_CONFLICT", err)
		}
	}
}
