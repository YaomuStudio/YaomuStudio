// Package modelgateway talks to the local flashserver management API
// (/api/v1/models) to expose model preload/resident state and to trigger
// preload/unload. It is a thin transport layer: it carries no business policy
// and never guesses a ref — callers pass the ref/id to preload.
package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxBody = 4 << 20

// Model is one entry of GET /api/v1/models models[].
// 新版 flashserver 用 model / bundle_ref；旧版用 ref。三者都保留并归一化。
type Model struct {
	Ref       string `json:"ref"`
	Model     string `json:"model"`
	BundleRef string `json:"bundle_ref"`
	CacheKey  string `json:"cache_key"`
	// WeightsRepo 是上游权重仓库（如 "k2-fsa/OmniVoice"），通常等于目录模型 ID；
	// ref 名可能被 flashserver 改写（如 "tts/omnivoice_flashrt"），用它兜底匹配。
	WeightsRepo    string   `json:"weights_repo"`
	Preload        string   `json:"preload"`
	Resident       string   `json:"resident"`
	ActiveRequests int      `json:"active_requests"`
	BundleCached   bool     `json:"bundle_cached"`
	WeightsCached  bool     `json:"weights_cached"`
	Capabilities   []string `json:"capabilities"`
}

// Identity 返回可用于匹配/展示的模型标识；兼容新旧 flashserver 字段。
func (m Model) Identity() string {
	for _, value := range []string{m.Ref, m.Model, m.BundleRef} {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// List is the GET /api/v1/models response.
type List struct {
	Models []Model `json:"models"`
	// loaded 是 resident 实例数组（对象），本层不使用；用 RawMessage 容忍任意形状，
	// 避免有实例驻留时整体解析失败把网关误判为不可达。
	Loaded []json.RawMessage `json:"loaded"`
}

// PreloadResult is the POST /api/v1/models/preload response.
type PreloadResult struct {
	JobID          string `json:"job_id"`
	Preload        string `json:"preload"`
	Ref            string `json:"ref"`
	Model          string `json:"model"`
	RequestedModel string `json:"requested_model"`
	State          string `json:"state"`
}

// JobEvent is one progress event of a preload/download job.
type JobEvent struct {
	Time    string `json:"time"`
	Phase   string `json:"phase"`
	Message string `json:"message"`
}

// Job is the GET /api/v1/jobs/{id} response. State is running/done/failed.
type Job struct {
	ID     string     `json:"id"`
	Type   string     `json:"type"`
	Ref    string     `json:"ref"`
	Model  string     `json:"model"`
	State  string     `json:"state"`
	Error  string     `json:"error"`
	Events []JobEvent `json:"events"`
}

// SchedulerSettings 是 /api/v1/settings 中与本地资源安全相关的调度字段子集。
type SchedulerSettings struct {
	MaxLoaded              int `json:"max_loaded"`
	IdleStopSeconds        int `json:"idle_stop_seconds"`
	NonGatedTimeoutSeconds int `json:"non_gated_timeout_seconds"`
}

// Settings is the GET /api/v1/settings response subset used by Core.
type Settings struct {
	Scheduler SchedulerSettings `json:"scheduler"`
}

// Client is a flashserver management API client.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New returns a client rooted at baseURL (e.g. http://127.0.0.1:8790).
func New(baseURL, token string) *Client {
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

// List fetches cached/resident models.
func (c *Client) List(ctx context.Context) (List, error) {
	var out List
	if err := c.do(ctx, http.MethodGet, "/api/v1/models", nil, &out); err != nil {
		return List{}, err
	}
	return out, nil
}

// Preload asks flashserver to preload ref (catalog id or bundle ref).
// 新版网关要求 model 字段；同时保留 ref 兼容旧版。
func (c *Client) Preload(ctx context.Context, ref string) (PreloadResult, error) {
	var out PreloadResult
	body := map[string]string{"model": ref, "ref": ref}
	if err := c.do(ctx, http.MethodPost, "/api/v1/models/preload", body, &out); err != nil {
		return PreloadResult{}, err
	}
	return out, nil
}

// Unload asks flashserver to unload a resolved ref.
// 新版网关要求 model 字段；同时保留 ref 兼容旧版。
func (c *Client) Unload(ctx context.Context, ref string, force bool) error {
	return c.do(ctx, http.MethodPost, "/api/v1/models/unload", map[string]any{
		"model": ref, "ref": ref, "force": force,
	}, nil)
}

// Job fetches a preload/download job's state and its exact error message.
func (c *Client) Job(ctx context.Context, id string) (Job, error) {
	var out Job
	if err := c.do(ctx, http.MethodGet, "/api/v1/jobs/"+id, nil, &out); err != nil {
		return Job{}, err
	}
	return out, nil
}

// Settings fetches the gateway settings document (management API).
func (c *Client) Settings(ctx context.Context) (Settings, error) {
	var out Settings
	if err := c.do(ctx, http.MethodGet, "/api/v1/settings", nil, &out); err != nil {
		return Settings{}, err
	}
	return out, nil
}

// EnsureSingleResident limits the gateway to one resident model when it is
// currently unlimited (max_loaded == 0). The gateway's default unlimited mode
// can overcommit a 12GB GPU across OCR/ASR/separation workers and hang long
// custom-route inference; one resident slot serializes eviction safely.
func (c *Client) EnsureSingleResident(ctx context.Context) (bool, error) {
	settings, err := c.Settings(ctx)
	if err != nil {
		return false, err
	}
	if settings.Scheduler.MaxLoaded != 0 {
		return false, nil
	}
	if err := c.do(ctx, http.MethodPatch, "/api/v1/settings", map[string]any{
		"scheduler": map[string]any{"max_loaded": 1},
	}, nil); err != nil {
		return false, err
	}
	return true, nil
}

func (c *Client) do(ctx context.Context, method, path string, reqBody, out any) error {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("X-Flashcli-Token", c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("model gateway %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &Error{Method: method, Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("model gateway %s %s: decode: %w", method, path, err)
		}
	}
	return nil
}

// Error is a non-2xx management API response.
type Error struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *Error) Error() string {
	b := e.Body
	if len(b) > 400 {
		b = b[:400]
	}
	return fmt.Sprintf("model gateway %s %s: status %d: %s", e.Method, e.Path, e.Status, b)
}

// Slug normalizes a model reference (bundle ref or catalog id) to its bare
// slug so a resolved ref such as "xym/Qwen3-ASR-1.0:1.0.3" matches a catalog id
// such as "Qwen/Qwen3-ASR-1.0".
func Slug(ref string) string {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if i := strings.LastIndexByte(ref, ':'); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndexByte(ref, '/'); i >= 0 {
		ref = ref[i+1:]
	}
	return ref
}
