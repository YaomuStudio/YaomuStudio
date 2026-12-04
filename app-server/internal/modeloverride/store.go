// Package modeloverride 持久化「槽位 → 选中模型」的用户覆盖。
//
// 规则文件（model-adapter-rules.json）里每个槽位有一个默认模型；本包允许用户在
// 应用内把某槽位换成 flashcli 目录里的其他（同类型）模型，执行时用覆盖值替换默认
// model_id，未设置时回退默认。覆盖保存在 Core 数据目录的 JSON 文件里，避免改规则
// 文件或加数据库迁移。
package modeloverride

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Store 是并发安全的槽位→模型覆盖存储，写时原子落盘。
type Store struct {
	mu   sync.RWMutex
	path string
	m    map[string]string
}

// New 创建存储并加载已存在的覆盖文件（不存在/损坏时视为空）。
func New(path string) *Store {
	s := &Store{path: path, m: map[string]string{}}
	if path == "" {
		return s
	}
	if raw, err := os.ReadFile(path); err == nil {
		var loaded map[string]string
		if json.Unmarshal(raw, &loaded) == nil {
			for slot, model := range loaded {
				if slot != "" && model != "" {
					s.m[slot] = model
				}
			}
		}
	}
	return s
}

// Get 返回槽位的覆盖模型；未设置为空串。
func (s *Store) Get(slot string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.m[slot]
}

// Snapshot 返回当前覆盖的副本。
func (s *Store) Snapshot() map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]string, len(s.m))
	for k, v := range s.m {
		out[k] = v
	}
	return out
}

// Set 设置覆盖；model 为空表示清除（恢复默认）。返回是否发生变化。
func (s *Store) Set(slot, model string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if model == "" {
		if _, ok := s.m[slot]; !ok {
			return false, nil
		}
		delete(s.m, slot)
		return true, s.persistLocked()
	}
	if s.m[slot] == model {
		return false, nil
	}
	s.m[slot] = model
	return true, s.persistLocked()
}

func (s *Store) persistLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.m, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
