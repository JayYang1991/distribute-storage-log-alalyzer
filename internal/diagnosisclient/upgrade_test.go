package diagnosisclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestUpgradeDrainsTasksBeforeHandOff(t *testing.T) {
	var claimed, completed, upgradeCalled atomic.Bool
	var claims atomic.Int32
	release := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()
	draining := make(chan struct{})
	var drainOnce sync.Once
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "register"):
			rt := model.DiagnosisRuntime{ID: "node", Approved: true}
			if claimed.Load() {
				rt.Upgrade = &model.ClientUpgrade{ID: "new-upgrade", Status: "queued"}
			}
			json.NewEncoder(w).Encode(rt)
		case strings.HasSuffix(r.URL.Path, "claim"):
			claims.Add(1)
			if claimed.CompareAndSwap(false, true) {
				json.NewEncoder(w).Encode(diagnosis.Task{Kind: "model_proxy", Run: model.DiagnosisRun{ID: "run"}, Agent: model.DiagnosisAgent{ExecutorID: "api"}, ModelRequest: &model.ExecutionModelRequest{Prompt: "test"}})
			} else {
				fmt.Fprint(w, "null")
			}
		case strings.HasSuffix(r.URL.Path, "chat/completions"):
			select {
			case <-release:
			case <-r.Context().Done():
				t.Error("running model task cancelled by upgrade")
				return
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"completed"}}]}`)
		case strings.HasSuffix(r.URL.Path, "model-status"):
			fmt.Fprint(w, `{"active":true}`)
		case strings.HasSuffix(r.URL.Path, "model-complete"):
			completed.Store(true)
			fmt.Fprint(w, `{}`)
		default:
			fmt.Fprint(w, "null")
		}
	}))
	defer manager.Close()
	handOff := errors.New("hand off")
	client := &Client{ManagerURL: manager.URL, Token: "test", WorkDir: filepath.Join(t.TempDir(), "work"), Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "openai", BaseURL: manager.URL + "/v1", Model: "test"}}}}
	// An unacknowledged prior report exercises the short retry interval without
	// changing production timing or using an artificial task counter.
	client.UpgradeReport = func() *model.ClientUpgradeReport {
		return &model.ClientUpgradeReport{ID: "old-upgrade", Status: "failed"}
	}
	client.OnState = func(state string) {
		if state == "draining_for_upgrade" {
			drainOnce.Do(func() { close(draining) })
		}
	}
	client.OnUpgrade = func(context.Context, *model.ClientUpgrade) error {
		upgradeCalled.Store(true)
		if !completed.Load() {
			t.Error("upgrade before result submission")
		}
		return handOff
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	select {
	case <-draining:
	case <-ctx.Done():
		t.Fatal("did not enter upgrade drain")
	}
	if upgradeCalled.Load() {
		t.Fatal("upgraded with in-flight work")
	}
	time.Sleep(100 * time.Millisecond)
	if claims.Load() != 1 {
		t.Fatal("continued claiming while draining", claims.Load())
	}
	finish()
	select {
	case err := <-done:
		if !errors.Is(err, handOff) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("upgrade handoff timed out")
	}
	if len(client.GetActiveTasks()) != 0 || !completed.Load() || !upgradeCalled.Load() {
		t.Fatal("work not drained")
	}
}
