package service

import (
	"context"
	"testing"
	"time"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

func TestProjectCardsCoreFields(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()

	created, err := env.svc.CreateProject(ctx, Idem{}, CreateProjectRequest{Name: "卡片项目"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	project := created.Body.(domain.Project)
	if project.EpisodeID == "" {
		t.Fatal("new project must have episode_id")
	}

	got, err := env.svc.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.EpisodeID != project.EpisodeID {
		t.Fatalf("episode_id = %q, want %q", got.EpisodeID, project.EpisodeID)
	}

	summaries, err := env.svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(summaries) != 1 || summaries[0].EpisodeID != project.EpisodeID {
		t.Fatalf("summary = %+v", summaries)
	}

	runResp, err := env.svc.CreateWorkflowRun(ctx, Idem{}, CreateWorkflowRunInput{
		ProjectID:       project.ID,
		Name:            "卡片 Run",
		SourceLanguage:  "zh",
		TargetLanguages: []string{"en"},
		Extract:         &domain.ExtractOptions{Mode: domain.ExtractModeASR},
	})
	if err != nil {
		t.Fatalf("CreateWorkflowRun: %v", err)
	}
	run := runResp.Body.(domain.WorkflowRun)
	if run.ModeType != "full_pipeline" {
		t.Fatalf("mode_type = %q, want full_pipeline", run.ModeType)
	}
	if run.Params == nil || run.Params.ExtractMode != domain.ExtractModeASROCR ||
		run.Params.OCRLanguage != domain.OCRLanguageChinese || run.Params.ASRLanguage != "zh" {
		t.Fatalf("params = %+v", run.Params)
	}

	summaries, err = env.svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects after run: %v", err)
	}
	if summaries[0].ModeType != "full_pipeline" {
		t.Fatalf("summary mode_type = %q, want full_pipeline", summaries[0].ModeType)
	}
}

// TestProjectSummaryLatestFailure 验证项目卡片摘要带上最近失败任务的安全错误，
// 且不包含底层异常文本。
func TestProjectSummaryLatestFailure(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	created, err := env.svc.CreateProject(ctx, Idem{}, CreateProjectRequest{Name: "失败摘要"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	project := created.Body.(domain.Project)
	run := env.seedRun(project.ID)

	now := time.Now().UTC()
	current, err := env.store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetWorkflowRun: %v", err)
	}
	running, err := env.store.UpdateRunStatus(ctx, current.ID, domain.RunStatusRunning, current.StateVersion, now)
	if err != nil {
		t.Fatalf("mark running: %v", err)
	}
	partial, err := env.store.UpdateRunStatus(ctx, current.ID, domain.RunStatusPartial, running.StateVersion, now)
	if err != nil {
		t.Fatalf("mark partial: %v", err)
	}
	task := domain.Task{
		ID:        store.NewID("task"),
		ProjectID: project.ID,
		RunID:     partial.ID,
		Kind:      domain.TaskKindSegment,
		NodeKey:   domain.NodeKeyClone,
		SegmentID: "seg-1",
		Language:  "en",
		Status:    domain.TaskStatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := env.store.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	queued, err := env.store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	failed, err := env.store.UpdateTaskResult(ctx, task.ID, domain.TaskStatusFailed, nil,
		&domain.ErrorInfo{
			Code:       domain.ErrorCodeInvalidRequest,
			MessageKey: "task.invalid_result_artifacts",
			Retryable:  false,
		}, queued.StateVersion, now)
	if err != nil {
		t.Fatalf("UpdateTaskResult: %v", err)
	}

	summaries, err := env.svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("summaries = %d, want 1", len(summaries))
	}
	failure := summaries[0].LatestRunFailure
	if failure == nil {
		t.Fatal("latest_run_failure missing")
	}
	if failure.TaskID != failed.ID || failure.NodeKey != string(domain.NodeKeyClone) ||
		failure.Language != "en" || failure.Code != string(domain.ErrorCodeInvalidRequest) ||
		failure.MessageKey != "task.invalid_result_artifacts" || failure.Retryable {
		t.Fatalf("latest_run_failure = %+v", failure)
	}
}

// TestProjectSummaryLatestFailurePrefersRootCause 验证 08 合成失败占位不会覆盖上游根因，
// 且 retryable 与 error.retryable/action_ids 口径一致。
func TestProjectSummaryLatestFailurePrefersRootCause(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	created, err := env.svc.CreateProject(ctx, Idem{}, CreateProjectRequest{Name: "根因摘要"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	project := created.Body.(domain.Project)
	run := env.seedRun(project.ID)
	now := time.Now().UTC()
	current, err := env.store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetWorkflowRun: %v", err)
	}
	running, err := env.store.UpdateRunStatus(ctx, current.ID, domain.RunStatusRunning, current.StateVersion, now)
	if err != nil {
		t.Fatalf("mark running: %v", err)
	}
	partial, err := env.store.UpdateRunStatus(ctx, run.ID, domain.RunStatusPartial, running.StateVersion, now)
	if err != nil {
		t.Fatalf("mark partial: %v", err)
	}

	seedFailed := func(node domain.PipelineNodeKey, at time.Time, info *domain.ErrorInfo) domain.Task {
		t.Helper()
		task := domain.Task{
			ID:        store.NewID("task"),
			ProjectID: project.ID,
			RunID:     partial.ID,
			Kind:      domain.TaskKindNode,
			NodeKey:   node,
			Status:    domain.TaskStatusQueued,
			CreatedAt: at,
			UpdatedAt: at,
		}
		if err := env.store.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask: %v", err)
		}
		queued, err := env.store.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		failed, err := env.store.UpdateTaskResult(ctx, task.ID, domain.TaskStatusFailed, nil, info, queued.StateVersion, at)
		if err != nil {
			t.Fatalf("UpdateTaskResult: %v", err)
		}
		return failed
	}

	root := seedFailed(domain.NodeKeyErase, now.Add(-2*time.Minute), &domain.ErrorInfo{
		Code: domain.ErrorCodeInvalidRequest, MessageKey: "task.erase_positions_missing",
	})
	seedFailed(domain.NodeKeyMix, now.Add(-time.Minute), &domain.ErrorInfo{
		Code: domain.ErrorCodeInvalidRequest, MessageKey: "task.mix_plan_invalid",
	})
	summaries, err := env.svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	failure := summaries[0].LatestRunFailure
	if failure == nil || failure.TaskID != root.ID || failure.NodeKey != string(domain.NodeKeyErase) ||
		failure.MessageKey != "task.erase_positions_missing" || !failure.Retryable {
		t.Fatalf("latest failure = %+v, want recoverable root cause %s", failure, root.ID)
	}

	retryable := seedFailed(domain.NodeKeyTranslate, now, &domain.ErrorInfo{
		Code: domain.ErrorCodeResourceExhausted, MessageKey: "error.resource_exhausted",
		Retryable: false, ActionIDs: []domain.ID{"retry_task"},
	})
	summaries, err = env.svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects after retryable task: %v", err)
	}
	failure = summaries[0].LatestRunFailure
	if failure == nil || failure.TaskID != retryable.ID || !failure.Retryable {
		t.Fatalf("latest failure = %+v, want retryable task %s", failure, retryable.ID)
	}
}

// TestProjectSummaryErasePositionsRetryable 验证全流程 asr_ocr 的历史 05 positions
// 失败在摘要中标记为可恢复，供卡片展示重新执行 04 的重试入口。
func TestProjectSummaryErasePositionsRetryable(t *testing.T) {
	env := newExportTestEnv(t)
	ctx := context.Background()
	created, err := env.svc.CreateProject(ctx, Idem{}, CreateProjectRequest{Name: "positions 恢复"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	project := created.Body.(domain.Project)
	runResp, err := env.svc.CreateWorkflowRun(ctx, Idem{}, CreateWorkflowRunInput{
		ProjectID:       project.ID,
		Name:            "positions run",
		SourceLanguage:  "zh",
		TargetLanguages: []string{"en"},
		Extract:         &domain.ExtractOptions{Mode: domain.ExtractModeASROCR, OCRLanguage: domain.OCRLanguageChinese},
	})
	if err != nil {
		t.Fatalf("CreateWorkflowRun: %v", err)
	}
	run := runResp.Body.(domain.WorkflowRun)
	now := time.Now().UTC()
	current, err := env.store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetWorkflowRun: %v", err)
	}
	running, err := env.store.UpdateRunStatus(ctx, current.ID, domain.RunStatusRunning, current.StateVersion, now)
	if err != nil {
		t.Fatalf("mark running: %v", err)
	}
	partial, err := env.store.UpdateRunStatus(ctx, run.ID, domain.RunStatusPartial, running.StateVersion, now)
	if err != nil {
		t.Fatalf("mark partial: %v", err)
	}
	task := domain.Task{
		ID:        store.NewID("task"),
		ProjectID: project.ID,
		RunID:     partial.ID,
		Kind:      domain.TaskKindNode,
		NodeKey:   domain.NodeKeyErase,
		Status:    domain.TaskStatusQueued,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := env.store.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	queued, err := env.store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	failedTask, err := env.store.UpdateTaskResult(ctx, task.ID, domain.TaskStatusFailed, nil, &domain.ErrorInfo{
		Code: domain.ErrorCodeInvalidRequest, MessageKey: "task.erase_positions_missing",
	}, queued.StateVersion, now)
	if err != nil {
		t.Fatalf("UpdateTaskResult: %v", err)
	}
	summaries, err := env.svc.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	failure := summaries[0].LatestRunFailure
	if failure == nil || !failure.Retryable || failure.MessageKey != "task.erase_positions_missing" {
		t.Fatalf("latest failure = %+v, want recoverable erase positions", failure)
	}
	finalRun, err := env.store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	if _, recovered := recoverableErasePositions(finalRun, []domain.Task{failedTask}); !recovered {
		t.Fatal("recoverableErasePositions = false, want true for asr_ocr erase positions failure")
	}
}

func TestAssetRoleForTask(t *testing.T) {
	cases := []struct {
		name      string
		task      domain.Task
		meta      *domain.MediaMeta
		assetType domain.AssetType
		role      domain.AssetRole
	}{
		{name: "segment", task: domain.Task{Kind: domain.TaskKindSegment}, role: domain.AssetRoleDubAudio},
		{
			name: "clone assembly",
			task: domain.Task{
				Kind:    domain.TaskKindNode,
				NodeKey: domain.NodeKeyClone,
				Params:  map[string]any{"op": "assemble"},
			},
			role: domain.AssetRoleFullDubAudio,
		},
		{
			name: "clone script",
			task: domain.Task{
				Kind:    domain.TaskKindNode,
				NodeKey: domain.NodeKeyClone,
				Params:  map[string]any{"op": "script", "out": "out.mp3"},
			},
			role: domain.AssetRoleFullDubAudio,
		},
		{name: "erase", task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeyErase}, role: domain.AssetRoleCleanVideo},
		{name: "extract", task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeyExtract}, assetType: domain.AssetTypeSubtitle, role: domain.AssetRoleSourceSubtitle},
		{name: "extract positions json", task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeyExtract}, assetType: domain.AssetTypeOther, role: ""},
		{name: "translate", task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeyTranslate}, assetType: domain.AssetTypeSubtitle, role: domain.AssetRoleTranslatedSubtitle},
		{name: "translate aux json", task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeyTranslate}, assetType: domain.AssetTypeOther, role: ""},
		{name: "mix", task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeyMix}, role: domain.AssetRoleFinalVideo},
		{
			name: "separate vocals",
			task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeySeparate},
			meta: &domain.MediaMeta{Role: "vocals"},
			role: domain.AssetRoleVoice,
		},
		{
			name: "separate background",
			task: domain.Task{Kind: domain.TaskKindNode, NodeKey: domain.NodeKeySeparate},
			meta: &domain.MediaMeta{Role: "background"},
			role: domain.AssetRoleAmbience,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if role := assetRoleForTask(tc.task, tc.meta, tc.assetType); role != tc.role {
				t.Fatalf("role = %q, want %q", role, tc.role)
			}
		})
	}
}
