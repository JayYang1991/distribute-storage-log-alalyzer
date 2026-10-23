package diagnosis

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestDiagnosisPreflight_AllBuiltin(t *testing.T) {
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-builtin",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-builtin", Name: "SRE Leader", Executor: "builtin"},
			{ID: "storage-builtin", Name: "Storage Expert", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-builtin"},
		},
	}
	runtimes := []model.DiagnosisRuntime{}
	now := time.Now().UTC()

	res := CheckPreflight(cfg, "Storage disk IO timeout", runtimes, now)
	if !res.Ready {
		t.Fatalf("expected preflight ready for all-builtin agents, got: %+v", res)
	}
	if res.HasOffline {
		t.Fatalf("expected HasOffline false, got: %+v", res)
	}
	if res.OfflineCount != 0 {
		t.Fatalf("expected 0 offline agents, got: %d", res.OfflineCount)
	}
}

func TestDiagnosisPreflight_RemoteOnline(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-builtin",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-builtin", Name: "SRE Leader", Executor: "builtin"},
			{ID: "storage-remote", Name: "Storage Expert", Executor: "remote", RuntimeIDs: []string{"rt-1"}},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-remote"},
		},
	}
	runtimes := []model.DiagnosisRuntime{
		{ID: "rt-1", Approved: true, LastSeen: now.Add(-10 * time.Second)},
	}

	res := CheckPreflight(cfg, "Storage write timeout", runtimes, now)
	if !res.Ready || res.HasOffline {
		t.Fatalf("expected online status for active runtime, got: %+v", res)
	}
}

func TestDiagnosisPreflight_RemoteOfflineWithFallback(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-builtin",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-builtin", Name: "SRE Leader", Executor: "builtin"},
			{ID: "fallback-builtin", Name: "General Specialist", Executor: "builtin"},
			{ID: "storage-remote", Name: "Storage Expert", Executor: "remote", RuntimeIDs: []string{"rt-1"}},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-remote", FallbackAgentID: "fallback-builtin"},
		},
	}
	runtimes := []model.DiagnosisRuntime{
		{ID: "rt-1", Approved: true, LastSeen: now.Add(-300 * time.Second)}, // Offline!
	}

	res := CheckPreflight(cfg, "Storage write timeout", runtimes, now)
	if !res.Ready {
		t.Fatalf("expected ready=true since fallback is available, got: %+v", res)
	}
	if !res.HasOffline || res.OfflineCount != 1 {
		t.Fatalf("expected HasOffline=true and 1 offline, got: %+v", res)
	}
	if !res.HasWarning {
		t.Fatalf("expected HasWarning=true, got: %+v", res)
	}
	// Check storage agent details
	foundStorage := false
	for _, a := range res.RequiredAgents {
		if a.Component == "Storage" {
			foundStorage = true
			if a.Status != "offline" || !a.CanFallback {
				t.Fatalf("expected storage agent status=offline, can_fallback=true, got: %+v", a)
			}
		}
	}
	if !foundStorage {
		t.Fatalf("missing storage component in preflight result: %+v", res)
	}
}

func TestDiagnosisPreflight_RemoteOfflineWithoutFallback(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-builtin",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-builtin", Name: "SRE Leader", Executor: "builtin"},
			{ID: "storage-remote", Name: "Storage Expert", Executor: "remote", RuntimeIDs: []string{"rt-1"}}, // No fallback!
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-remote"},
		},
	}
	runtimes := []model.DiagnosisRuntime{
		{ID: "rt-1", Approved: true, LastSeen: now.Add(-300 * time.Second)}, // Offline!
	}

	res := CheckPreflight(cfg, "Storage write timeout", runtimes, now)
	if res.Ready {
		t.Fatalf("expected ready=false since agent is offline without fallback, got: %+v", res)
	}
	if !res.HasOffline || res.OfflineCount != 1 {
		t.Fatalf("expected HasOffline=true and 1 offline, got: %+v", res)
	}
}
