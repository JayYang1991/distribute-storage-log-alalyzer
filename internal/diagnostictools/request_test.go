package diagnostictools

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestToolRequestSupportsAllCatalogParameters(t *testing.T) {
	rt := reflect.TypeOf(ToolRequest{})
	known := make(map[string]bool, rt.NumField())
	for i := 0; i < rt.NumField(); i++ {
		tag := rt.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name != "" {
			known[name] = true
		}
	}
	for _, tool := range ToolCatalog() {
		for param := range tool.Parameters {
			if !known[param] {
				t.Errorf("Tool %q declares parameter %q which is missing from ToolRequest struct json tags", tool.Name, param)
			}
		}
	}
}

func TestToolRequestUnmarshalBatchEvidenceAndSandboxTools(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "register_remote_evidence_items",
			raw:  `{"name":"register_remote_evidence","items":[{"file":"216.100.72.74/eds/log","start_line":18807,"end_line":18807,"excerpt":"Space statistic error","statement":"INDEX 空间统计查询 ERROR"},{"file":"216.100.72.74/eds/log","start_line":18340,"end_line":18341,"excerpt":"multi_list is null","statement":"GC分析器报错"}]}`,
		},
		{
			name: "register_local_evidence_items",
			raw:  `{"name":"register_local_evidence","items":[{"materialization_id":"mat-1","start_line":10,"end_line":12,"excerpt":"timeout","statement":"timeout err"}]}`,
		},
		{
			name: "sandbox_push",
			raw:  `{"name":"sandbox_push","dest":"probe.py","content":"print(1)"}`,
		},
		{
			name: "sandbox_exec",
			raw:  `{"name":"sandbox_exec","command":"python3 probe.py /inputs/","work_dir":"sub","timeout_sec":120,"max_bytes":65536}`,
		},
		{
			name: "sandbox_pull",
			raw:  `{"name":"sandbox_pull","path":"summary.json","max_bytes":1024}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var req ToolRequest
			if err := json.Unmarshal([]byte(tc.raw), &req); err != nil {
				t.Fatalf("json.Unmarshal(%s) failed: %v", tc.name, err)
			}
			// Also verify re-marshaling preserves batch items for client.go downstream handling.
			out, err := json.Marshal(req)
			if err != nil {
				t.Fatalf("json.Marshal(%s) failed: %v", tc.name, err)
			}
			if tc.name == "register_remote_evidence_items" && (!strings.Contains(string(out), `"items"`) || len(req.Items) != 2) {
				t.Fatalf("expected 2 preserved batch items, got len=%d json=%s", len(req.Items), string(out))
			}
		})
	}
}
