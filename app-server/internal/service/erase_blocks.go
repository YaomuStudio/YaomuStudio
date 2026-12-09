package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/store"
)

// ExecuteEraseBlocksRequest 把当前 revision 的擦除块提交为本地 05 任务。
// 这是人工校正页的后置二次擦除，不重开 Run，也不改变历史审核状态。
type ExecuteEraseBlocksRequest struct {
	TrackID    string  `json:"track_id"`
	RevisionID string  `json:"revision_id"`
	FPS        float64 `json:"fps"`
	// BlockIDs 可选：只执行指定选框（用于单选框重跑）；空表示整轨全部。
	BlockIDs []string `json:"block_ids,omitempty"`
}

// ExecuteEraseTaskResult 描述一组选框对应的本地 05 任务。
type ExecuteEraseTaskResult struct {
	TaskID   string   `json:"task_id"`
	Source   string   `json:"source"`
	BlockIDs []string `json:"block_ids"`
}

// ExecuteEraseBlocksResponse 返回按 clean/source 分组创建的任务。
type ExecuteEraseBlocksResponse struct {
	TaskIDs []string                 `json:"task_ids"`
	Tasks   []ExecuteEraseTaskResult `json:"tasks,omitempty"`
}

type erasePosition struct {
	StartFrame int    `json:"start_frame"`
	EndFrame   int    `json:"end_frame"`
	BBox       [4]int `json:"bbox"`
}

// ExecuteEraseBlocks 将 revision 中的 EraseBlock 物化为 positions 文档，
// 为 clean/source 各自创建一个无 Run 归属的 05 本地任务。Runner 完成后由
// PrepareNodeResult 登记新的 clean_video 资产，页面重读项目即可预览。
func (s *Service) ExecuteEraseBlocks(
	ctx context.Context,
	idem Idem,
	projectID string,
	req ExecuteEraseBlocksRequest,
) (Response, error) {
	if projectID == "" || req.TrackID == "" || req.RevisionID == "" {
		return Response{}, invalidRequestf("project_id, track_id and revision_id are required")
	}
	fps := req.FPS
	if fps <= 0 {
		fps = 30
	}
	if fps < 1 || fps > 240 {
		return Response{}, invalidRequestf("fps must be between 1 and 240")
	}
	var events []domain.DomainEvent
	var taskIDs []string
	var taskResults []ExecuteEraseTaskResult
	resp, err := s.write(ctx, "erase_blocks.execute", idem, 202, func(ctx context.Context, tx *store.Tx) (any, error) {
		track, err := tx.GetSubtitleTrack(ctx, domain.ID(req.TrackID))
		if err != nil {
			return nil, mapReference(err, "subtitle track")
		}
		if track.ProjectID != domain.ID(projectID) {
			return nil, invalidRequestf("subtitle track does not belong to project %s", projectID)
		}
		revision, err := tx.GetSubtitleRevision(ctx, domain.ID(req.RevisionID))
		if err != nil {
			return nil, mapReference(err, "subtitle revision")
		}
		if revision.TrackID != track.ID {
			return nil, invalidRequestf("subtitle revision does not belong to track %s", req.TrackID)
		}
		if len(revision.EraseBlocks) == 0 {
			return nil, invalidRequestf("revision has no erase blocks")
		}
		selected := revision.EraseBlocks
		if len(req.BlockIDs) > 0 {
			byID := make(map[domain.ID]domain.EraseBlock, len(revision.EraseBlocks))
			for _, block := range revision.EraseBlocks {
				byID[block.ID] = block
			}
			selected = make([]domain.EraseBlock, 0, len(req.BlockIDs))
			seen := make(map[domain.ID]struct{}, len(req.BlockIDs))
			for _, rawID := range req.BlockIDs {
				id := domain.ID(rawID)
				if _, duplicate := seen[id]; duplicate {
					continue
				}
				block, ok := byID[id]
				if !ok {
					return nil, invalidRequestf("erase block %s is not in revision %s", rawID, req.RevisionID)
				}
				seen[id] = struct{}{}
				selected = append(selected, block)
			}
			if len(selected) == 0 {
				return nil, invalidRequestf("no matching erase blocks")
			}
		}
		run, found, err := tx.LatestRunForProject(ctx, domain.ID(projectID))
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, executionUnverified()
		}
		assets, err := tx.ListProjectAssets(ctx, domain.ID(projectID))
		if err != nil {
			return nil, err
		}
		var originalVideo, cleanVideo domain.Asset
		hasOriginal, hasClean := false, false
		for _, asset := range assets {
			if asset.Status != domain.AssetStatusReady || asset.Type != domain.AssetTypeVideo {
				continue
			}
			switch asset.Role {
			case domain.AssetRoleOriginal:
				// 原片是所有补擦的唯一重擦来源；保留最早/唯一原件。
				if !hasOriginal || asset.ImportedAt.Before(originalVideo.ImportedAt) {
					originalVideo = asset
					hasOriginal = true
				}
			case domain.AssetRoleCleanVideo:
				if !hasClean || asset.ImportedAt.After(cleanVideo.ImportedAt) {
					cleanVideo = asset
					hasClean = true
				}
			}
		}
		if !hasOriginal || originalVideo.Path == "" {
			return nil, invalidRequestf("no ready original video asset for erase blocks")
		}
		groups := map[domain.EraseBlockSource][]domain.EraseBlock{}
		for _, block := range selected {
			source := block.Source
			if source == "" {
				source = domain.EraseBlockSourceClean
			}
			groups[source] = append(groups[source], block)
		}
		sources := make([]domain.EraseBlockSource, 0, len(groups))
		for source := range groups {
			sources = append(sources, source)
		}
		sort.Slice(sources, func(i, j int) bool { return sources[i] < sources[j] })
		now := s.Now()
		for _, source := range sources {
			blocks := groups[source]
			// clean 选框：以纯净版为最终画面基底，但擦除模型始终从原片重擦；
			// source 选框：直接从原片重擦，不叠加纯净版补丁。
			if source == domain.EraseBlockSourceClean && (!hasClean || cleanVideo.Path == "") {
				return nil, invalidRequestf("no ready clean video asset for erase blocks")
			}
			positions := make([]erasePosition, 0, len(blocks))
			for _, block := range blocks {
				area := (block.BBox[2] - block.BBox[0]) * (block.BBox[3] - block.BBox[1])
				if area > 90000 {
					return nil, invalidRequestf("erase block %s bbox is too large (%d px); split it into smaller selections", block.ID, area)
				}
				start := int(float64(block.StartMs) * fps / 1000.0)
				end := int(float64(block.EndMs)*fps/1000.0) - 1
				if start < 0 {
					start = 0
				}
				if end < start+4 {
					end = start + 4
				}
				positions = append(positions, erasePosition{StartFrame: start, EndFrame: end, BBox: block.BBox})
			}
			encoded, err := json.Marshal(positions)
			if err != nil {
				return nil, fmt.Errorf("encode erase positions: %w", err)
			}
			dir := s.projectDir(projectID)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create erase positions dir: %w", err)
			}
			file, err := os.CreateTemp(dir, "erase-positions-*.json")
			if err != nil {
				return nil, fmt.Errorf("create erase positions file: %w", err)
			}
			path := file.Name()
			written, writeErr := file.Write(encoded)
			if writeErr == nil && written != len(encoded) {
				writeErr = fmt.Errorf("short write")
			}
			syncErr := file.Sync()
			closeErr := file.Close()
			if writeErr != nil || syncErr != nil || closeErr != nil {
				_ = os.Remove(path)
				if writeErr != nil {
					return nil, fmt.Errorf("write erase positions: %w", writeErr)
				}
				if syncErr != nil {
					return nil, fmt.Errorf("sync erase positions: %w", syncErr)
				}
				return nil, fmt.Errorf("close erase positions: %w", closeErr)
			}
			sum := sha256.Sum256(encoded)
			assetID := store.NewID("asset")
			positionsAsset := domain.Asset{
				ID:         assetID,
				ProjectID:  domain.ID(projectID),
				Type:       domain.AssetTypeOther,
				Name:       "srt_positions.json",
				Path:       path,
				SizeBytes:  int64(written),
				SHA256:     hex.EncodeToString(sum[:]),
				Status:     domain.AssetStatusReady,
				ImportedAt: now,
			}
			if err := tx.CreateAsset(ctx, positionsAsset); err != nil {
				_ = os.Remove(path)
				return nil, err
			}
			if err := tx.AddAssetLocation(ctx, domain.AssetLocation{
				ID:        store.NewID("loc"),
				AssetID:   assetID,
				Path:      path,
				Source:    domain.LocationSourceManagedCopy,
				Owner:     domain.LocationOwnerApp,
				Available: true,
				CreatedAt: now,
			}); err != nil {
				_ = os.Remove(path)
				return nil, err
			}
			taskParams, lock, err := freezeTaskParams(run, domain.NodeKeyErase, map[string]any{
				"erase_mode": string(domain.EraseModeDialogOnly),
			})
			if err != nil {
				_ = os.Remove(path)
				return nil, err
			}
			inputIDs := []string{string(originalVideo.ID)}
			if source == domain.EraseBlockSourceClean {
				inputIDs = append(inputIDs, string(cleanVideo.ID))
			}
			inputIDs = append(inputIDs, string(assetID))
			digest, err := taskInputDigest(CreateTaskRequest{
				ProjectID:        projectID,
				Kind:             domain.TaskKindNode,
				NodeKey:          domain.NodeKeyErase,
				InputRevisionIDs: inputIDs,
				Params:           taskParams,
				ModelLock:        lock,
			})
			if err != nil {
				_ = os.Remove(path)
				return nil, err
			}
			inputRevisionIDs := []domain.ID{originalVideo.ID}
			if source == domain.EraseBlockSourceClean {
				inputRevisionIDs = append(inputRevisionIDs, cleanVideo.ID)
			}
			inputRevisionIDs = append(inputRevisionIDs, assetID)
			task := domain.Task{
				ID:               store.NewID("task"),
				ProjectID:        domain.ID(projectID),
				Kind:             domain.TaskKindNode,
				NodeKey:          domain.NodeKeyErase,
				Status:           domain.TaskStatusQueued,
				Progress:         0,
				ArtifactIDs:      []domain.ID{},
				InputRevisionIDs: inputRevisionIDs,
				InputDigest:      digest,
				Params:           taskParams,
				ModelLock:        lock,
				CreatedAt:        now,
				UpdatedAt:        now,
			}
			stepID := stepIDForTask(task.Kind, task.NodeKey)
			task.Steps = []domain.TaskStep{{
				StepID:    stepID,
				Status:    domain.StepStatusPending,
				AttemptNo: 1,
				Epoch:     s.opts.ServerEpoch,
			}}
			if err := tx.CreateTask(ctx, task); err != nil {
				_ = os.Remove(path)
				return nil, err
			}
			if err := tx.CreateAttempt(ctx, domain.Attempt{
				ID:        store.NewID("attempt"),
				TaskID:    task.ID,
				StepID:    stepID,
				AttemptNo: 1,
				Epoch:     s.opts.ServerEpoch,
				Status:    domain.StepStatusPending,
			}); err != nil {
				_ = os.Remove(path)
				return nil, err
			}
			if err := s.stageEvent(ctx, tx, &events, domain.DomainEvent{
				Type:         "task.created",
				ProjectID:    task.ProjectID,
				TaskID:       task.ID,
				StateVersion: task.StateVersion,
				Data: map[string]any{
					"kind":     task.Kind,
					"node_key": task.NodeKey,
					"status":   task.Status,
					"source":   source,
				},
			}); err != nil {
				_ = os.Remove(path)
				return nil, err
			}
			events = append(events, domain.DomainEvent{
				Type:         "task.queued",
				ProjectID:    task.ProjectID,
				TaskID:       task.ID,
				StateVersion: task.StateVersion,
			})
			taskIDs = append(taskIDs, string(task.ID))
			blockIDs := make([]string, 0, len(blocks))
			for _, block := range blocks {
				blockIDs = append(blockIDs, string(block.ID))
			}
			taskResults = append(taskResults, ExecuteEraseTaskResult{
				TaskID: string(task.ID), Source: string(source), BlockIDs: blockIDs,
			})
		}
		return ExecuteEraseBlocksResponse{TaskIDs: taskIDs, Tasks: taskResults}, nil
	})
	if err != nil {
		return Response{}, err
	}
	s.publish(events...)
	s.notify()
	return resp, nil
}
