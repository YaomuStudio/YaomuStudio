package openai

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/modeladapter"
)

// asrAdapterID 与 scheduler 的 asrAdapterID 对齐；只有该适配器由本执行器处理。
const asrAdapterID = "asr"

// asrOutputName 是 04 节点产物契约要求的唯一 UTF-8 SRT 文件名。
const asrOutputName = "source.srt"

// Executor 用 OpenAI 网关执行 ASR 槽位，实现 scheduler.Executor 接口。
// 只处理 asr 适配器；其余适配器由 Router 回落到进程 Runner。
type Executor struct {
	client   *Client
	registry *modeladapter.Registry
}

// NewExecutor 构造 ASR HTTP 执行器。
func NewExecutor(client *Client, registry *modeladapter.Registry) *Executor {
	return &Executor{client: client, registry: registry}
}

// Execute 转写并合成 source.srt；返回的 Result 绑定必须与请求一致。
func (e *Executor) Execute(ctx context.Context, req execadapter.Request, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	binding := execadapter.Binding{
		Workspace: req.Workspace, ServerEpoch: req.ServerEpoch,
		TaskID: req.TaskID, StepID: req.StepID, Attempt: req.Attempt,
	}
	if req.Adapter.ID != asrAdapterID {
		return execadapter.Result{
			Error:     &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "adapter not handled", Retryable: false},
			Binding:   binding,
			OutputDir: req.OutputDir,
		}
	}
	adapters := e.registry.ListForSlot("asr")
	if len(adapters) == 0 {
		return execadapter.Result{
			Error:     &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no asr adapter rule", Retryable: false},
			Binding:   binding,
			OutputDir: req.OutputDir,
		}
	}
	adapter := adapters[0]

	audioPath, _ := req.Params["input"].(string)
	if strings.TrimSpace(audioPath) == "" {
		return execadapter.Result{
			Error:     &execadapter.ExecError{Code: string(domain.ErrorCodeInvalidRequest), Message: "asr input audio missing", Retryable: false},
			Binding:   binding,
			OutputDir: req.OutputDir,
		}
	}
	language, _ := req.Params["language"].(string)

	if logf != nil {
		logf("runner", "asr via flashcli gateway", 1)
	}
	srt, err := e.client.TranscribeSRT(ctx, adapter, audioPath, language)
	if err != nil {
		return execadapter.Result{Error: callFailure(err), Binding: binding, OutputDir: req.OutputDir}
	}
	if err := writeSRTOutput(req.OutputDir, srt); err != nil {
		return execadapter.Result{
			Error:     &execadapter.ExecError{Code: string(domain.ErrorCodeWorkerExited), Message: "write asr srt failed", Retryable: false},
			Binding:   binding,
			OutputDir: req.OutputDir,
		}
	}
	if progress != nil {
		progress("asr", 1, 1)
	}
	return execadapter.Result{
		Binding:   binding,
		OutputDir: req.OutputDir,
		Outputs:   []execadapter.Output{{RelPath: asrOutputName, SizeBytes: int64(len(srt))}},
	}
}

func writeSRTOutput(dir, srt string) error {
	if dir == "" {
		return fmt.Errorf("output dir empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, asrOutputName), []byte(srt), 0o600)
}

// callFailure 把传输层错误映射为执行器安全错误（Code 直接是领域错误码）。
func callFailure(err error) *execadapter.ExecError {
	if callErr, ok := err.(*CallError); ok {
		return &execadapter.ExecError{Code: string(callErr.Code), Message: callErr.MessageKey, Retryable: callErr.Retryable}
	}
	return &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "error.capability_unverified", Retryable: true}
}

// Fallback 处理非 asr 适配器（通常是进程 Runner 的 execadapter.RoutingHolder）。
type Fallback interface {
	Execute(ctx context.Context, req execadapter.Request, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result
}

// Router 按适配器把执行路由到 HTTP 执行器（asr）或回落执行器（其余）。
type Router struct {
	asr      *Executor
	fallback Fallback
}

// NewRouter 构造路由执行器；fallback 为 nil 时非 asr 任务直接返回错误。
func NewRouter(asr *Executor, fallback Fallback) *Router {
	return &Router{asr: asr, fallback: fallback}
}

// Execute 实现 scheduler.Executor 接口。
func (r *Router) Execute(ctx context.Context, req execadapter.Request, progress execadapter.ProgressFunc, logf execadapter.LogFunc) execadapter.Result {
	if req.Adapter.ID == asrAdapterID {
		return r.asr.Execute(ctx, req, progress, logf)
	}
	if r.fallback == nil {
		return execadapter.Result{
			Error: &execadapter.ExecError{Code: string(domain.ErrorCodeCapabilityUnverified), Message: "no executor for adapter", Retryable: false},
			Binding: execadapter.Binding{
				Workspace: req.Workspace, ServerEpoch: req.ServerEpoch,
				TaskID: req.TaskID, StepID: req.StepID, Attempt: req.Attempt,
			},
			OutputDir: req.OutputDir,
		}
	}
	return r.fallback.Execute(ctx, req, progress, logf)
}
