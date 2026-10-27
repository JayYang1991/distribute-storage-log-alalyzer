package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"fmt"
	"sync"
	"testing"
	"time"
)

func queueModelRequests(s *Server, rt model.DiagnosisRuntime, count int) {
	s.modelProxyMu.Lock()
	defer s.modelProxyMu.Unlock()
	s.modelProxyRequests = map[string]*modelProxyRequest{}
	for n := 0; n < count; n++ {
		id := fmt.Sprintf("model-%03d", n)
		s.modelProxyRequests[id] = &modelProxyRequest{runtimeID: rt.ID, ctx: context.Background(), response: make(chan modelProxyResponse, 1), task: diagnosis.Task{Kind: "model_proxy", JobID: id, Run: model.DiagnosisRun{ID: id, StartedAt: time.Now().Add(time.Duration(n) * time.Second)}}}
	}
}
func capacityTestRuntime(t *testing.T, s *Server) model.DiagnosisRuntime {
	rt := executionTestRuntime(t, s)
	rt.HostCapability = &model.HostExecutionCapability{HostNative: true, MaxConcurrency: 1}
	if e := s.store.SaveDiagnosisRuntime(rt); e != nil {
		t.Fatal(e)
	}
	return rt
}
func TestModelProxyConcurrentClaimsRespectRuntimeCapacity(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := capacityTestRuntime(t, s)
	queueModelRequests(s, rt, 12)
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := 0
	for n := 0; n < 24; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if task := s.claimExecutionModel(rt); task != nil {
				mu.Lock()
				claimed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if claimed != 1 {
		t.Fatalf("runtime capacity 1 was oversubscribed: claimed %d", claimed)
	}
}
func queueNativeDiagnosis(t *testing.T, s *Server, rt model.DiagnosisRuntime) {
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "remote", Executor: "remote", ExecutorID: "api", RuntimeIDs: []string{rt.ID}, Instructions: "inspect"}, {ID: "sre", Executor: "builtin", Instructions: "review"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "remote"}}, SREAgentID: "sre"}
	job, e := diagnosis.NewJob("admin", "archive", "storage errors", cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.store.CreateDiagnosis(job); e != nil {
		t.Fatal(e)
	}
}
func TestModelProxyAndDiagnosisShareRuntimeCapacity(t *testing.T) {
	for _, first := range []string{"model", "diagnosis"} {
		t.Run(first, func(t *testing.T) {
			s, _ := diagnosisServer(t)
			rt := capacityTestRuntime(t, s)
			queueNativeDiagnosis(t, s, rt)
			queueModelRequests(s, rt, 2)
			if first == "model" {
				if s.claimExecutionModel(rt) == nil {
					t.Fatal("model not claimed")
				}
				task, e := s.claimDiagnosis(rt.ID)
				if e != nil || task != nil {
					t.Fatalf("native diagnosis admitted while model active: task returned=%v error=%v", task != nil, e)
				}
			} else {
				task, e := s.claimDiagnosis(rt.ID)
				if e != nil || task == nil {
					t.Fatalf("native not claimed: %v", e)
				}
				if s.claimExecutionModel(rt) != nil {
					t.Fatal("model ignored active native diagnosis")
				}
			}
		})
	}
}

func TestRuntimeTaskFairnessAndProxyFIFO(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := capacityTestRuntime(t, s)
	queueNativeDiagnosis(t, s, rt)
	queueModelRequests(s, rt, 3)
	first, err := s.claimRuntimeTask(rt)
	if err != nil || first == nil || first.JobID != "model-000" {
		t.Fatalf("first claim: %v %v", first, err)
	}
	s.modelProxyMu.Lock()
	s.modelProxyRequests[first.JobID].completed = true
	s.modelProxyMu.Unlock()
	second, err := s.claimRuntimeTask(rt)
	if err != nil || second == nil || second.Kind == "model_proxy" {
		t.Fatalf("diagnosis starved: task returned=%v error=%v", second != nil, err)
	}
}

func TestCanceledModelClaimReleasesCapacity(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := capacityTestRuntime(t, s)
	queueModelRequests(s, rt, 3)
	ctx, cancel := context.WithCancel(context.Background())
	s.modelProxyRequests["model-000"].ctx = ctx
	first := s.claimExecutionModel(rt)
	if first == nil || first.JobID != "model-000" {
		t.Fatal("FIFO first request not claimed")
	}
	cancel()
	second := s.claimExecutionModel(rt)
	if second == nil || second.JobID != "model-001" {
		t.Fatal("canceled claim did not release capacity or FIFO order lost")
	}
}
