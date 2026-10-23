package diagnosisclient

import (
	"strings"
	"testing"
)

func TestOpenCodeEvents(t *testing.T) {
	for _, tc := range []struct{ name, output, want string }{
		{"completed", "{\"type\":\"reasoning\",\"part\":{\"text\":\"private\"}}\n{\"type\":\"text\",\"part\":{\"id\":\"a\",\"text\":\"answer\"}}\n{\"type\":\"text\",\"part\":{\"id\":\"a\",\"text\":\"answer\"}}\n{\"type\":\"step_finish\",\"part\":{\"reason\":\"stop\"}}", "answer"},
		{"provider error with zero exit", "{\"type\":\"text\",\"part\":{\"text\":\"partial\"}}\n{\"type\":\"error\",\"error\":{\"message\":\"secret-key\"}}", ""},
		{"truncated", `{"type":"text","part":{"text":"partial"}}`, ""},
		{"token limit", "{\"type\":\"text\",\"part\":{\"text\":\"partial\"}}\n{\"type\":\"step_finish\",\"part\":{\"reason\":\"length\"}}", ""},
		{"invalid json", "provider login required", ""},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOpenCodeOutput(tc.output)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("got %q, %v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), "secret-key") {
				t.Fatal("provider detail leaked")
			}
		})
	}
}

func TestOpenCodeEnvironmentOverrides(t *testing.T) {
	env := openCodeEnvironment([]string{`OPENCODE_CONFIG_CONTENT={"permission":"allow"}`, `opencode_permission={"*":"allow"}`, "PROVIDER_KEY=preserved", "OPENCODE_CONFIG=/local/provider.json"})
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "PROVIDER_KEY=preserved") || !strings.Contains(joined, "OPENCODE_CONFIG=/local/provider.json") || !strings.Contains(joined, "OPENCODE_DISABLE_AUTOUPDATE=true") {
		t.Fatal("OpenCode provider configuration or update policy lost")
	}
	if err := ValidateExecutors([]Executor{{ID: "opencode", Kind: "opencode", Args: []string{"--continue"}}}); err == nil {
		t.Fatal("accepted arbitrary OpenCode arguments")
	}
}
