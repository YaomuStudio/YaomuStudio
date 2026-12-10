package service

import (
	"context"
	"errors"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modelgateway"
)

// ErrModelGatewayUnavailable 表示本进程未接 flashserver 网关。
var ErrModelGatewayUnavailable = errors.New("model gateway is not configured")

// ErrModelSlotUnknown 表示请求的槽位不在规则集内。
var ErrModelSlotUnknown = errors.New("unknown model slot")

// ModelSlot 是模型页的固定槽位定义（来自 model-adapter-rules）。
type ModelSlot struct {
	Slot         string
	ModelID      string
	ModelRef     string
	Aliases      []string
	Capabilities []string
}

// ModelSlotView 是槽位与 flashserver 实时状态的合并视图。
type ModelSlotView struct {
	Slot           string   `json:"slot"`
	ModelID        string   `json:"modelId"`
	Ref            string   `json:"ref,omitempty"`
	Preload        string   `json:"preload"`
	Resident       string   `json:"resident"`
	ActiveRequests int      `json:"activeRequests"`
	BundleCached   bool     `json:"bundleCached"`
	WeightsCached  bool     `json:"weightsCached"`
	Capabilities   []string `json:"capabilities"`
	// ModelOverride 是用户在应用内为该槽位选中的模型（空表示用规则默认 ModelID）。
	ModelOverride string `json:"modelOverride,omitempty"`
	// 最近一次预载 job 的状态与接口原始错误（失败时透传给界面）。
	JobID    string `json:"jobId,omitempty"`
	JobState string `json:"jobState,omitempty"`
	JobError string `json:"jobError,omitempty"`
}

// ModelGatewayView 是模型页聚合结果。
type ModelGatewayView struct {
	Reachable bool            `json:"reachable"`
	Error     string          `json:"error,omitempty"`
	Slots     []ModelSlotView `json:"slots"`
}

const (
	preloadAbsent   = "absent"
	residentStopped = "stopped"
)

// ModelGateway 合并固定槽位与 flashserver 的预载/驻留状态。
// 网关不可达时不报错：返回槽位定义并置 Reachable=false，由 UI 提示未连接。
func (s *Service) ModelGateway(ctx context.Context) ModelGatewayView {
	view := ModelGatewayView{Slots: make([]ModelSlotView, 0, len(s.modelSlots))}
	var models []modelgateway.Model
	if s.modelGateway == nil {
		view.Error = ErrModelGatewayUnavailable.Error()
	} else if list, err := s.modelGateway.List(ctx); err != nil {
		view.Error = err.Error()
	} else {
		view.Reachable = true
		models = list.Models
	}
	for _, def := range s.modelSlots {
		modelID, ref := s.effectiveModel(def)
		item := ModelSlotView{
			Slot:          def.Slot,
			ModelID:       modelID,
			ModelOverride: s.modelOverride(def.Slot),
			Capabilities:  def.Capabilities,
			Preload:       preloadAbsent,
			Resident:      residentStopped,
		}
		// 匹配以「槽位选中的有效模型」为准（覆盖优先），否则换了模型后状态对不上。
		matchDef := ModelSlot{Slot: def.Slot, ModelID: modelID, ModelRef: ref,
			Aliases: def.Aliases, Capabilities: def.Capabilities}
		if m, ok := matchModel(matchDef, models); ok {
			item.Ref = m.Identity()
			item.Preload = m.Preload
			item.Resident = m.Resident
			item.ActiveRequests = m.ActiveRequests
			item.BundleCached = m.BundleCached
			item.WeightsCached = m.WeightsCached
		}
		if jobID := s.modelJobID(def.Slot); jobID != "" {
			// 接口返回的 job 状态/错误原样回传：即使模型已下载，失败原因也要能显示。
			item.JobID = jobID
			if s.modelGateway != nil {
				if job, err := s.modelGateway.Job(ctx, jobID); err == nil {
					item.JobState = job.State
					item.JobError = job.Error
				}
			}
		}
		view.Slots = append(view.Slots, item)
	}
	return view
}

func (s *Service) modelJobID(slot string) string {
	s.modelJobsMu.Lock()
	defer s.modelJobsMu.Unlock()
	return s.modelJobs[slot]
}

func (s *Service) setModelJobID(slot, jobID string) {
	s.modelJobsMu.Lock()
	defer s.modelJobsMu.Unlock()
	if jobID == "" {
		delete(s.modelJobs, slot)
		return
	}
	s.modelJobs[slot] = jobID
}

// setOnlyModelJob 只保留最近一次预载的 job：点一个槽位不会让别的槽位也显示下载中。
func (s *Service) setOnlyModelJob(slot, jobID string) {
	s.modelJobsMu.Lock()
	defer s.modelJobsMu.Unlock()
	for key := range s.modelJobs {
		delete(s.modelJobs, key)
	}
	if jobID != "" {
		s.modelJobs[slot] = jobID
	}
}

// PreloadModelSlot 以槽位配置的 ref（回退 model_id）触发 flashserver 预载。
func (s *Service) PreloadModelSlot(ctx context.Context, slot string) (ModelSlotView, error) {
	def, ok := s.modelSlot(slot)
	if !ok {
		return ModelSlotView{}, ErrModelSlotUnknown
	}
	if s.modelGateway == nil {
		return ModelSlotView{}, ErrModelGatewayUnavailable
	}
	modelID, ref := s.effectiveModel(def)
	// 优先按槽位配置的原始 ref 预载：flashserver 多数情况能直接解析 weights_repo
	// （如 Tencent-Hunyuan/Hy-MT2-7B、cpadyun/melband-roformer），这样也保留用户
	// 在模型页手动填写的 ref。只有原始 ref 预载失败时，才用 matchModel 通过
	// weights_repo 兜底匹配到网关 catalog 里被改写的真实 ref（如 xym/hymt2_7b_fp8、
	// aodianyun/MiniMax-Remover:1.0.5）再试一次，避免把能用的原始名改写坏。
	res, err := s.modelGateway.Preload(ctx, ref)
	if err != nil {
		matchDef := ModelSlot{Slot: def.Slot, ModelID: modelID, ModelRef: ref,
			Aliases: def.Aliases, Capabilities: def.Capabilities}
		if list, lerr := s.modelGateway.List(ctx); lerr == nil {
			if m, ok := matchModel(matchDef, list.Models); ok {
				if id := strings.TrimSpace(m.Identity()); id != "" && id != ref {
					if retry, rerr := s.modelGateway.Preload(ctx, id); rerr == nil {
						res, err = retry, nil
					}
				}
			}
		}
	}
	if err != nil {
		return ModelSlotView{}, err
	}
	// 只保留本次预载 job：避免之前点过的其他槽位继续显示「下载中」。
	s.setOnlyModelJob(slot, res.JobID)
	return findSlotView(s.ModelGateway(ctx), slot), nil
}

// UnloadModelSlot 先按 slug 解析出 flashserver 的实际 ref，再卸载。
func (s *Service) UnloadModelSlot(ctx context.Context, slot string, force bool) (ModelSlotView, error) {
	def, ok := s.modelSlot(slot)
	if !ok {
		return ModelSlotView{}, ErrModelSlotUnknown
	}
	if s.modelGateway == nil {
		return ModelSlotView{}, ErrModelGatewayUnavailable
	}
	list, err := s.modelGateway.List(ctx)
	if err != nil {
		return ModelSlotView{}, err
	}
	m, ok := matchModel(def, list.Models)
	if !ok {
		return ModelSlotView{}, errors.New("model slot is not loaded")
	}
	if err := s.modelGateway.Unload(ctx, m.Ref, force); err != nil {
		return ModelSlotView{}, err
	}
	s.setModelJobID(slot, "")
	return findSlotView(s.ModelGateway(ctx), slot), nil
}

func (s *Service) modelSlot(slot string) (ModelSlot, bool) {
	for _, def := range s.modelSlots {
		if def.Slot == slot {
			return def, true
		}
	}
	return ModelSlot{}, false
}

func findSlotView(view ModelGatewayView, slot string) ModelSlotView {
	for _, item := range view.Slots {
		if item.Slot == slot {
			return item
		}
	}
	return ModelSlotView{Slot: slot}
}

// matchModel 用 slug 归一化把槽位配置（ref/id/别名）与 flashserver 列表项
// 对上，避免依赖 catalog id 与解析后 bundle ref 的 namespace 差异。
func matchModel(def ModelSlot, models []modelgateway.Model) (modelgateway.Model, bool) {
	candidates := make([]string, 0, 2+len(def.Aliases))
	candidates = append(candidates, def.ModelRef, def.ModelID)
	candidates = append(candidates, def.Aliases...)
	want := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		if slug := modelgateway.Slug(c); slug != "" {
			want[slug] = struct{}{}
		}
	}
	if len(want) == 0 {
		return modelgateway.Model{}, false
	}
	for _, m := range models {
		// ref 名可能被 flashserver 改写（omnivoice_flashrt / hymt2_7b_fp8），
		// 再用上游 weights_repo（k2-fsa/OmniVoice、Tencent-Hunyuan/Hy-MT2-7B）兜底。
		for _, key := range []string{m.Identity(), m.Ref, m.Model, m.BundleRef, m.WeightsRepo} {
			slug := modelgateway.Slug(key)
			if slug == "" {
				continue
			}
			if _, ok := want[slug]; ok {
				return m, true
			}
		}
	}
	return modelgateway.Model{}, false
}

func (s *Service) modelOverride(slot string) string {
	if s.modelOverrides == nil {
		return ""
	}
	return s.modelOverrides.Get(slot)
}

// effectiveModel 返回槽位的有效模型：用户覆盖优先，否则规则默认（model_ref 回退 model_id）。
func (s *Service) effectiveModel(def ModelSlot) (modelID, ref string) {
	if override := s.modelOverride(def.Slot); override != "" {
		return override, override
	}
	ref = strings.TrimSpace(def.ModelRef)
	if ref == "" {
		ref = def.ModelID
	}
	return def.ModelID, ref
}

// SetSlotModel 设置某槽位选中的模型；modelID 为空表示恢复默认（清除覆盖）。
func (s *Service) SetSlotModel(ctx context.Context, slot, modelID string) (ModelSlotView, error) {
	if _, ok := s.modelSlot(slot); !ok {
		return ModelSlotView{}, ErrModelSlotUnknown
	}
	if s.modelOverrides == nil {
		return ModelSlotView{}, ErrModelGatewayUnavailable
	}
	if _, err := s.modelOverrides.Set(slot, strings.TrimSpace(modelID)); err != nil {
		return ModelSlotView{}, err
	}
	return findSlotView(s.ModelGateway(ctx), slot), nil
}
