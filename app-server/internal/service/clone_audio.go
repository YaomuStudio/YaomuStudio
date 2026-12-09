package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

const cloneAudioAssemblyOut = "full.wav"

// errCloneAudioPlanNotReady 表示完整音轨合成所需的选择/候选尚未就绪；推进时
// 等待下一次提交，不创建缺输入任务。
var errCloneAudioPlanNotReady = errors.New("clone audio plan input not ready")

// frozenCloneAudioPlan 是 07 完整音轨合成的冻结计划。
//
// 与 08 视频合成不同，这里只按译文时间轴放置已选句级配音，间隔保持静音；
// 输出长度由最后一个句段的播放结束时间决定，对齐 demo full 模式的成品音频。
type frozenCloneAudioPlan struct {
	InputIDs []domain.ID
	Digest   string
	Params   map[string]any
}

// cloneAudioAssemblyRequired 报告这次运行的克隆成品必须包含一条完整配音轨。
//
// 音色克隆工具、全流程和含克隆的专属链路都产出完整配音轨，供下载与抽卡采用；
// 全流程的最终交付仍是 08 成片，完整配音轨不替代成片审核。
func cloneAudioAssemblyRequired(run domain.WorkflowRun) bool {
	switch run.Template {
	case templateVoiceClone, templateFullPipeline:
		return true
	case templateCustomPipeline:
		for _, node := range run.Nodes {
			if node.Key == domain.NodeKeyClone {
				return true
			}
		}
	}
	return false
}

func isCloneAudioAssemblyParams(params map[string]any) bool {
	op, _ := params["op"].(string)
	return op == "assemble"
}

// isCloneAudioAssemblyTask 识别 07 的完整音轨任务（无 SegmentID，op=assemble）。
func isCloneAudioAssemblyTask(task domain.Task) bool {
	return task.Kind == domain.TaskKindNode &&
		task.NodeKey == domain.NodeKeyClone &&
		task.SegmentID == "" &&
		isCloneAudioAssemblyParams(task.Params)
}

// latestCloneAudioAssemblyTask 返回该语言最近一次完整音轨任务；候选选择变化后
// 会产生新的确定性任务，旧任务保留为历史。
func latestCloneAudioAssemblyTask(tasks []domain.Task, language string) (domain.Task, bool) {
	var latest domain.Task
	found := false
	for _, task := range tasks {
		if task.Language != language || !isCloneAudioAssemblyTask(task) {
			continue
		}
		if !found || task.CreatedAt.After(latest.CreatedAt) ||
			(task.CreatedAt.Equal(latest.CreatedAt) && task.ID > latest.ID) {
			latest = task
			found = true
		}
	}
	return latest, found
}

// freezeCloneAudioPlan 把当前译稿与每句已选候选投影为一次受控 FFmpeg 混音。
//
// 输入路径保持在项目托管位置；调度层 PrepareTaskExecution 会按冻结资产 ID
// 复制到任务专属目录并重写 path。计划摘要包含 revision、选择 ID、顺序和
// 时间轴，候选选择或译稿变化会产生新的任务身份。
func (s *Service) freezeCloneAudioPlan(
	ctx context.Context,
	tx *store.Tx,
	snap *pipelineSnapshot,
	revision domain.SubtitleRevision,
	language string,
) (frozenCloneAudioPlan, error) {
	work, err := s.segmentWorkForRevision(ctx, tx, snap, revision, language)
	if err != nil {
		return frozenCloneAudioPlan{}, err
	}
	if len(revision.Segments) == 0 {
		return frozenCloneAudioPlan{}, invalidRequestf("clone revision contains no subtitle cues")
	}

	inputIDs := make([]domain.ID, 0, len(revision.Segments)+1)
	inputIDs = append(inputIDs, revision.ID)
	selectionIDs := make([]domain.ID, 0, len(revision.Segments))
	audio := make([]exportAudioInput, 0, len(revision.Segments))
	for _, segment := range revision.Segments {
		selection, selErr := tx.GetCandidateSelection(ctx, segment.ID, language)
		if selErr != nil && !errors.Is(selErr, domain.ErrNotFound) {
			return frozenCloneAudioPlan{}, mapReference(selErr, "current sentence selection")
		}
		candidates, err := tx.ListAudioCandidates(ctx, segment.ID, language, &segment.ContentRevision)
		if err != nil {
			return frozenCloneAudioPlan{}, err
		}
		var chosen *domain.AudioCandidate
		if selErr == nil && selection.Revision == segment.ContentRevision {
			for i := range candidates {
				if candidates[i].ID == selection.CandidateID {
					chosen = &candidates[i]
					break
				}
			}
			if chosen == nil || !candidateMatchesWork(snap.tasks, *chosen, work[segment.ID].CacheKey) {
				return frozenCloneAudioPlan{}, invalidRequestf(
					"sentence selection does not match frozen generation dependencies for language %s", language)
			}
		} else {
			// 当前选择已推进到新 revision 时，旧 Run 仍用自己冻结 revision 的候选
			// 合成完整音轨；这里只读取候选，不改写当前选择。
			for i := range candidates {
				if candidates[i].IsRecommended && candidateMatchesWork(snap.tasks, candidates[i], work[segment.ID].CacheKey) {
					chosen = &candidates[i]
					break
				}
			}
			if chosen == nil {
				for i := range candidates {
					if candidateMatchesWork(snap.tasks, candidates[i], work[segment.ID].CacheKey) {
						chosen = &candidates[i]
						break
					}
				}
			}
			if chosen == nil {
				return frozenCloneAudioPlan{}, fmt.Errorf(
					"%w: segment %s has no voice candidate for its frozen revision", errCloneAudioPlanNotReady, segment.ID)
			}
		}
		asset, err := pipelineAsset(ctx, tx, snap.run.ProjectID, chosen.AudioAssetID)
		if err != nil {
			return frozenCloneAudioPlan{}, err
		}
		if !isPipelineAudio(asset) {
			return frozenCloneAudioPlan{}, invalidRequestf("selected sentence asset is not audio")
		}
		path, err := exportAssetPath(asset)
		if err != nil {
			return frozenCloneAudioPlan{}, err
		}
		audio = append(audio, exportAudioInput{
			Path:    path,
			Volume:  exportVoiceVolume,
			StartMs: segment.StartMs,
		})
		inputIDs = append(inputIDs, asset.ID)
		selectionIDs = append(selectionIDs, chosen.ID)
	}

	text := renderSRT(revision.Segments)
	params := map[string]any{
		"language":    language,
		"op":          "assemble",
		"inputs":      audioInputParams(audio),
		"out":         cloneAudioAssemblyOut,
		"audio_codec": "pcm_s16le",
		"sample_rate": exportSampleRate,
	}
	digest, err := mixPlanDigest(snap, revision, language, inputIDs, selectionIDs, text, params)
	if err != nil {
		return frozenCloneAudioPlan{}, err
	}
	return frozenCloneAudioPlan{InputIDs: inputIDs, Digest: digest, Params: params}, nil
}

// ensureCloneAudioAssembly 在句级克隆全部成功后创建一条完整音轨任务。
// 失败只登记为 07 自身任务（不把刚提交成功的句级结果拖回滚）。
func (s *Service) ensureCloneAudioAssembly(
	ctx context.Context,
	tx *store.Tx,
	snap *pipelineSnapshot,
	language string,
	revision *domain.SubtitleRevision,
	events *[]domain.DomainEvent,
) error {
	if revision == nil || !cloneAudioAssemblyRequired(*snap.run) {
		return nil
	}
	complete, err := s.cloneComplete(ctx, tx, snap, language, revision)
	if err != nil || !complete {
		return err
	}
	plan, err := s.freezeCloneAudioPlan(ctx, tx, snap, *revision, language)
	if err != nil {
		if errors.Is(err, errCloneAudioPlanNotReady) {
			return nil
		}
		return s.ensureCloneAudioAssemblyFailure(ctx, tx, snap, language, revision, err, events)
	}
	return s.ensureNodeTask(ctx, tx, snap, domain.NodeKeyClone, language,
		plan.InputIDs, plan.Digest, plan.Params, events)
}

// refreshCloneAudioAssembly 在抽卡采用后把新的选择投影成一条新的完整音轨任务。
//
// 仅对“成品是一条完整音轨”的 Run 生效（音色克隆工具、含克隆的专属链路）；
// 每次采用都生成新的任务身份（旧任务/产物保留为历史），已成功 Run 也不重开。
func (s *Service) refreshCloneAudioAssembly(
	ctx context.Context, tx *store.Tx, projectID domain.ID, language, segmentID string,
	events *[]domain.DomainEvent,
) error {
	run, found, err := tx.LatestRunForProject(ctx, projectID)
	if err != nil || !found {
		return err
	}
	if !cloneAudioAssemblyRequired(run) {
		return nil
	}
	languageEnabled := false
	for _, item := range run.Languages {
		if item == language {
			languageEnabled = true
			break
		}
	}
	if !languageEnabled {
		return nil
	}
	tpl, err := pipelineTemplateForRun(run)
	if err != nil {
		// 未知模板/旧 Run：不因抽卡失败拖回选用本身。
		return nil
	}
	snap, err := s.loadPipelineSnapshot(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	revision := translationRevisionForRun(snap, language, tpl)
	if revision == nil || !revisionContainsSegment(*revision, segmentID) {
		return nil
	}
	complete, err := s.cloneComplete(ctx, tx, snap, language, revision)
	if err != nil || !complete {
		return err
	}
	plan, err := s.freezeCloneAudioPlan(ctx, tx, snap, *revision, language)
	if err != nil {
		if errors.Is(err, errCloneAudioPlanNotReady) {
			return nil
		}
		return s.ensureCloneAudioAssemblyFailure(ctx, tx, snap, language, revision, err, events)
	}
	// 每次“采用”都产出新版本：时间戳只用于任务身份，不进入 FFmpeg 参数消费。
	coreTaskParams(plan.Params)["selection_applied_at"] = strconv.FormatInt(s.Now().UnixNano(), 10)
	return s.ensureNodeTask(ctx, tx, snap, domain.NodeKeyClone, language,
		plan.InputIDs, plan.Digest, plan.Params, events)
}

func revisionContainsSegment(revision domain.SubtitleRevision, segmentID string) bool {
	for _, segment := range revision.Segments {
		if string(segment.ID) == segmentID {
			return true
		}
	}
	return false
}

// ensureCloneAudioAssemblyFailure 为无法构建完整音轨的当前选择登记一次可读失败。
// 任务带 op=assemble 标记，状态聚合据此把 07 收敛为失败；修复选择后新的计划
// 会以不同身份创建新任务。
func (s *Service) ensureCloneAudioAssemblyFailure(
	ctx context.Context,
	tx *store.Tx,
	snap *pipelineSnapshot,
	language string,
	revision *domain.SubtitleRevision,
	cause error,
	events *[]domain.DomainEvent,
) error {
	params := map[string]any{
		"language": language,
		"op":       "assemble",
		"out":      cloneAudioAssemblyOut,
	}
	coreTaskParams(params)["clone_audio_plan_error"] = true
	inputIDs := []string{revision.ID}
	inputHash, err := taskInputDigest(CreateTaskRequest{
		RunID:            snap.run.ID,
		Kind:             domain.TaskKindNode,
		NodeKey:          domain.NodeKeyClone,
		Language:         language,
		InputRevisionIDs: inputIDs,
		Params:           params,
	})
	if err != nil {
		return err
	}
	id := pipelineTaskID(snap.run.ID, string(domain.NodeKeyClone), language, "", inputHash)
	if _, exists := snap.taskByID[id]; exists {
		return nil
	}
	now := s.Now()
	task := domain.Task{
		ID:               id,
		ProjectID:        snap.run.ProjectID,
		RunID:            snap.run.ID,
		Kind:             domain.TaskKindNode,
		NodeKey:          domain.NodeKeyClone,
		Language:         language,
		Status:           domain.TaskStatusFailed,
		Progress:         0,
		ArtifactIDs:      []domain.ID{},
		InputRevisionIDs: []domain.ID{revision.ID},
		InputDigest:      inputHash,
		Params:           params,
		Error: &domain.ErrorInfo{
			Code:       domain.ErrorCodeInvalidRequest,
			MessageKey: "task.clone_audio_plan_invalid",
			Retryable:  false,
			ActionIDs:  []domain.ID{},
		},
		CreatedAt: now,
		UpdatedAt: now,
		Steps: []domain.TaskStep{{
			StepID: stepIDForTask(domain.TaskKindNode, domain.NodeKeyClone),
			Status: domain.StepStatusFailed, AttemptNo: 1, Epoch: s.opts.ServerEpoch,
		}},
	}
	if err := tx.CreateTask(ctx, task); err != nil {
		return err
	}
	if err := s.stageEvent(ctx, tx, events, domain.DomainEvent{
		Type:         "task.created",
		ProjectID:    task.ProjectID,
		TaskID:       task.ID,
		StateVersion: task.StateVersion,
		Data: map[string]any{
			"kind":       task.Kind,
			"node_key":   task.NodeKey,
			"segment_id": task.SegmentID,
			"language":   task.Language,
			"status":     task.Status,
		},
	}); err != nil {
		return err
	}
	if err := s.stageEvent(ctx, tx, events, domain.DomainEvent{
		Type:         "task.failed",
		ProjectID:    task.ProjectID,
		TaskID:       task.ID,
		StateVersion: task.StateVersion,
		Data: map[string]any{
			"code":        task.Error.Code,
			"message_key": task.Error.MessageKey,
		},
	}); err != nil {
		return err
	}
	if s.log != nil {
		s.log.Warn("service", "service.clone_audio_plan_invalid", map[string]any{
			"run_id":   string(snap.run.ID),
			"language": language,
			"error":    cause.Error(),
		})
	}
	snap.tasks = append(snap.tasks, task)
	snap.taskByID[task.ID] = task
	return nil
}

// BackfillMissingCloneAudio 为已经成功、但还没有完整音轨的克隆运行补一条合成任务。
//
// 只处理 SUCCEEDED。进行中的运行会在句级任务提交后自行创建；失败和取消的运行不重开。
func (s *Service) BackfillMissingCloneAudio(ctx context.Context) error {
	if !s.opts.PipelineOrchestration || s.opts.WorkspaceID == "" {
		return nil
	}
	summaries, err := s.store.ListProjectSummaries(ctx, domain.ID(s.opts.WorkspaceID))
	if err != nil {
		return err
	}
	for _, summary := range summaries {
		runs, err := s.store.ListProjectRuns(ctx, summary.ID)
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Status != domain.RunStatusSucceeded || !cloneAudioAssemblyRequired(run) {
				continue
			}
			var events []domain.DomainEvent
			err := s.store.DoTx(ctx, func(tx *store.Tx) error {
				snap, err := s.loadPipelineSnapshot(ctx, tx, run.ID)
				if err != nil {
					return err
				}
				if snap.run.Status != domain.RunStatusSucceeded || !cloneAudioAssemblyRequired(*snap.run) {
					return nil
				}
				tpl, err := pipelineTemplateForRun(*snap.run)
				if err != nil {
					return err
				}
				for _, language := range snap.run.Languages {
					revision := translationRevisionForRun(snap, language, tpl)
					if err := s.ensureCloneAudioAssembly(ctx, tx, snap, language, revision, &events); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			if len(events) == 0 {
				continue
			}
			s.publish(events...)
			s.notify()
			if s.log != nil {
				s.log.Info("service", "service.clone_audio_backfill", map[string]any{
					"run_id": string(run.ID),
					"events": len(events),
				})
			}
		}
	}
	return nil
}
