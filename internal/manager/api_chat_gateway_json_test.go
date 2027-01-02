package manager

import "testing"

func TestExtractFirstJSONObjectIgnoresTrailingBraces(t *testing.T) {
	raw := "```json\n{\"action\":\"status\",\"note\":\"a}b\"}\n```\n补充说明 {not json}"
	got := extractFirstJSONObject(raw)
	want := `{"action":"status","note":"a}b"}`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	rawProse := `结果如下：{"ok":true,"nested":{"k":"v"}} 后续 {extra}`
	if got := extractFirstJSONObject(rawProse); got != `{"ok":true,"nested":{"k":"v"}}` {
		t.Fatalf("prose trailing brace case: got %q", got)
	}
}
