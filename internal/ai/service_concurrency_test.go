package ai

import (
	"context"
	"dist-log-analyzer/internal/model"
	"strings"
	"testing"
)

func proxyConversationService() *Service {
	cfg := model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: "runtime", ExecutorID: "model", ContextWindow: 32768, MaxTokens: 1024}
	s := &Service{cfg: cfg, executionProxy: &executionProxy{}}
	s.client = s.newClient(cfg)
	return s
}

func TestConcurrentReportTokenUsageBelongsToItsOwnRequest(t *testing.T) {
	s := proxyConversationService()
	s.assembler = NewContextAssembler(AssemblerOptions{})
	s.SetExecutionProxy(func(_ context.Context, _ model.AIConfig, r model.ExecutionModelRequest) (string, TokenUsage, error) {
		if strings.Contains(r.Prompt, "alice-report") {
			return "alice answer", TokenUsage{PromptTokens: 11, CompletionTokens: 12, PromptCacheHitTokens: 3}, nil
		}
		return "bob answer", TokenUsage{PromptTokens: 21, CompletionTokens: 22, PromptCacheHitTokens: 8}, nil
	})
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan *model.AIAnalysisResult, 1)
	errs := make(chan error, 1)
	go func() {
		result, e := s.StreamAnalyzeReportWithOptions(context.Background(), "alice", &model.DiagnosisReport{ArchiveID: "arc", ArchiveName: "alice-report"}, nil, func(string) error { close(started); <-release; return nil })
		errs <- e
		done <- result
	}()
	<-started
	bob, e := s.StreamAnalyzeReportWithOptions(context.Background(), "bob", &model.DiagnosisReport{ArchiveID: "arc", ArchiveName: "bob-report"}, nil, func(string) error { return nil })
	close(release)
	alice := <-done
	aliceErr := <-errs
	if e != nil || aliceErr != nil {
		t.Fatalf("report failed: %v %v", e, aliceErr)
	}
	if alice.PromptTokens != 11 || alice.CompletionTokens != 12 || alice.CacheHitTokens != 3 || bob.PromptTokens != 21 || bob.CompletionTokens != 22 || bob.CacheHitTokens != 8 {
		t.Fatalf("requests shared token accounting: alice=%+v bob=%+v", alice, bob)
	}
}

func TestAIConfigurationSnapshotsDoNotMutateSharedClients(t *testing.T) {
	temperature := 0.2
	cfg := model.AIConfig{BaseURL: "http://model.invalid", Model: "global", Temperature: &temperature, Models: []model.AIModelProfile{{ID: "profile", Model: "global", APIKey: "test-key", Temperature: &temperature}}}
	s := &Service{executionProxy: &executionProxy{}}
	if e := s.UpdateConfig(cfg); e != nil {
		t.Fatal(e)
	}
	cfg.Models[0].APIKey = "caller mutation"
	temperature = 1.9
	snapshot := s.GetConfig()
	if snapshot.Models[0].APIKey != "test-key" || *snapshot.Temperature != 0.2 {
		t.Fatal("configuration retained caller-owned memory")
	}
	snapshot.Models[0].Model = "wrong-model"
	*snapshot.Models[0].Temperature = 1.7
	client, effective := s.getClientForUser("alice")
	effective.Models[0].Model = "wrong-user-model"
	if client.cfg.Models[0].Model != "global" || s.GetConfig().Models[0].Model != "global" {
		t.Fatal("configuration snapshot mutated a shared client or global profile")
	}
}
