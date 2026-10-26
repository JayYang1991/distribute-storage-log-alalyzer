package diagnosisclient

import (
	"testing"
)

func TestAGYTerminalResultRequired(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"event":"step_update","step_update":{"text_delta":"sample"}}`, false},
		{`{"event":"result","result":{"status":"SUCCESS","response":"OK"}}`, true},
		{`{"event":"result","result":{"status":"SUCCESS","response":""}}`, false},
		{`{"event":"result","result":{"status":"ERROR","error":"quota"}}`, false},
	} {
		got, e := parseAGYOutput(tc.body)
		if (e == nil) != tc.ok || tc.ok && got != "OK" {
			t.Fatalf("%s: %q %v", tc.body, got, e)
		}
	}
	if e := ValidateExecutors([]Executor{{ID: "agy", Kind: "agy", Args: []string{"--continue"}}}); e == nil {
		t.Fatal("unsafe extra args accepted")
	}
}
