package diagnostictools

import (
	"encoding/json"
	"testing"
)

func TestSharedKnowledgeVersionField(t *testing.T) {
	var req ToolRequest
	if err := json.Unmarshal([]byte(`{"name":"search_diagnostic_knowledge","software_version":"1.2.3"}`), &req); err != nil || req.SoftwareVersion != "1.2.3" {
		t.Fatalf("version contract: %+v %v", req, err)
	}
	if err := json.Unmarshal([]byte(`{"name":"global_search","file_b":"sibling"}`), &req); err == nil {
		t.Fatal("cross-tool field accepted")
	}
}
