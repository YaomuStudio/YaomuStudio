package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/execadapter"
)

func TestSubtitleEraseExecutionReceivesTaskCacheDir(t *testing.T) {
	var seen execadapter.Request
	fake := &fakeExecutor{result: func(req execadapter.Request) execadapter.Result {
		seen = req
		return execadapter.Result{
			OutputDir: req.OutputDir,
			Binding:   requestBinding(req),
		}
	}}
	e := newEnv(t, envOptions{executor: fake})
	task := e.seedTask(e.seedProject(), "", domain.NodeKeyErase)

	cl, claimed, err := e.sched.claim(context.Background(), task.ID)
	if err != nil || !claimed {
		t.Fatalf("claim: %t %v", claimed, err)
	}
	e.sched.execute(context.Background(), cl)

	want := filepath.Join(e.data, "work", string(task.ID), "cache")
	if seen.CacheDir != want {
		t.Fatalf("cache dir = %q, want %q", seen.CacheDir, want)
	}
	if info, err := os.Stat(want); err != nil || !info.IsDir() {
		t.Fatalf("cache dir not created: %v", err)
	}
}

func TestNonEraseExecutionDoesNotReceiveCacheDir(t *testing.T) {
	var seen execadapter.Request
	fake := &fakeExecutor{result: func(req execadapter.Request) execadapter.Result {
		seen = req
		return execadapter.Result{
			OutputDir: req.OutputDir,
			Binding:   requestBinding(req),
		}
	}}
	e := newEnv(t, envOptions{executor: fake})
	task := e.seedTask(e.seedProject(), "", domain.NodeKeyAnalyze)

	cl, claimed, err := e.sched.claim(context.Background(), task.ID)
	if err != nil || !claimed {
		t.Fatalf("claim: %t %v", claimed, err)
	}
	e.sched.execute(context.Background(), cl)

	if seen.CacheDir != "" {
		t.Fatalf("cache dir = %q, want empty", seen.CacheDir)
	}
}
