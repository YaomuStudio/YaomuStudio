package scheduler

import (
	"slices"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
)

func TestErrorInfoForCapabilityCodes(t *testing.T) {
	cases := []struct {
		name       string
		task       domain.Task
		result     execadapter.Result
		wantCode   domain.ErrorCode
		wantKey    string
		retryable  bool
		wantAction []domain.ID
	}{
		{
			name:       "translate runtime unavailable asks for model setup",
			result:     capabilityResult("MODEL_RUNTIME_UNAVAILABLE", false, "open_model_setup"),
			wantCode:   domain.ErrorCodeModelNotInstalled,
			wantKey:    "task.worker_error",
			wantAction: []domain.ID{"open_model_setup"},
		},
		{
			name:       "capability unavailable maps to model not installed",
			result:     capabilityResult("CAPABILITY_UNAVAILABLE", false, "open_model_setup"),
			wantCode:   domain.ErrorCodeModelNotInstalled,
			wantKey:    "task.worker_error",
			wantAction: []domain.ID{"open_model_setup"},
		},
		{
			name:       "invalid adapter params map to invalid request",
			result:     capabilityResult("CAPABILITY_INVALID_PARAMS", false),
			wantCode:   domain.ErrorCodeInvalidRequest,
			wantKey:    "task.worker_error",
			wantAction: []domain.ID{"retry_task"},
		},
		{
			name:       "erase missing OCR positions gets a specific reason",
			task:       domain.Task{NodeKey: domain.NodeKeyErase},
			result:     execadapter.Result{Error: &execadapter.ExecError{Code: "CAPABILITY_INVALID_PARAMS", Message: "positions 必须是非空路径", Retryable: false}},
			wantCode:   domain.ErrorCodeInvalidRequest,
			wantKey:    "task.erase_positions_missing",
			wantAction: []domain.ID{},
		},
		{
			name:       "adapter failure stays worker exited",
			result:     capabilityResult("CAPABILITY_FAILED", true),
			wantCode:   domain.ErrorCodeWorkerExited,
			wantKey:    "task.worker_error",
			retryable:  true,
			wantAction: []domain.ID{"retry_task"},
		},
		{
			name:       "gateway request timeout maps to retryable model timeout",
			result:     capabilityResult(domain.ExecCodeGatewayTimeout, true),
			wantCode:   domain.ErrorCodeWorkerExited,
			wantKey:    "task.model_timeout",
			retryable:  true,
			wantAction: []domain.ID{"retry_task"},
		},
		{
			name:       "erase timeout maps to retryable media timeout",
			task:       domain.Task{NodeKey: domain.NodeKeyErase},
			result:     capabilityResult("CAPABILITY_TIMEOUT", true),
			wantCode:   domain.ErrorCodeWorkerExited,
			wantKey:    "task.media_tool_timeout",
			retryable:  true,
			wantAction: []domain.ID{"retry_task"},
		},
		{
			name:       "ocr with no subtitles gets specific reason without retry action",
			task:       domain.Task{NodeKey: domain.NodeKeyExtract},
			result:     capabilityResult(domain.ExecCodeOCRNoSubtitles, false),
			wantCode:   domain.ErrorCodeInvalidRequest,
			wantKey:    "task.ocr_no_subtitles",
			retryable:  false,
			wantAction: []domain.ID{},
		},
		{
			name:       "gateway placement failure gets actionable resource message",
			task:       domain.Task{NodeKey: domain.NodeKeyTranslate},
			result:     capabilityResult(string(domain.ErrorCodeResourceExhausted), true),
			wantCode:   domain.ErrorCodeResourceExhausted,
			wantKey:    "error.resource_exhausted",
			retryable:  true,
			wantAction: []domain.ID{"retry_task"},
		},
		{
			name:       "erase gateway busy maps to resource exhausted",
			task:       domain.Task{NodeKey: domain.NodeKeyErase},
			result:     capabilityResult("CAPABILITY_BUSY", true),
			wantCode:   domain.ErrorCodeResourceExhausted,
			wantKey:    "error.resource_busy",
			retryable:  true,
			wantAction: []domain.ID{"retry_task"},
		},
		{
			name:       "erase gpu out of memory maps to resource exhausted with gpu hint",
			task:       domain.Task{NodeKey: domain.NodeKeyErase},
			result:     capabilityResult("CAPABILITY_GPU_OOM", true),
			wantCode:   domain.ErrorCodeResourceExhausted,
			wantKey:    "task.gpu_out_of_memory",
			retryable:  true,
			wantAction: []domain.ID{"retry_task"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info := errorInfoFor(tc.task, tc.result)
			if info == nil {
				t.Fatal("errorInfoFor returned nil")
			}
			if info.Code != tc.wantCode {
				t.Fatalf("code = %s, want %s", info.Code, tc.wantCode)
			}
			if info.MessageKey != tc.wantKey {
				t.Fatalf("message key = %q, want %q", info.MessageKey, tc.wantKey)
			}
			if info.Retryable != tc.retryable {
				t.Fatalf("retryable = %v, want %v", info.Retryable, tc.retryable)
			}
			if !slices.Equal(info.ActionIDs, tc.wantAction) {
				t.Fatalf("actions = %v, want %v", info.ActionIDs, tc.wantAction)
			}
		})
	}
}

func capabilityResult(code string, retryable bool, actions ...string) execadapter.Result {
	return execadapter.Result{Error: &execadapter.ExecError{
		Code:      code,
		Message:   "adapter error",
		Retryable: retryable,
		ActionIDs: actions,
	}}
}
