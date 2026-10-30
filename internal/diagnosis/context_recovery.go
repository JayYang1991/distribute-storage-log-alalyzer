package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

type recoveryReceipt struct {
	ResultRef   string `json:"result_ref,omitempty"`
	Tool        string `json:"tool"`
	RequestHash string `json:"request_hash"`
	ResultHash  string `json:"result_hash"`
	Succeeded   bool   `json:"succeeded"`
}

func newRecoveryReceipt(tool string, request, result []byte, err error) recoveryReceipt {
	r, s := sha256.Sum256(request), sha256.Sum256(result)
	var object struct {
		ResultRef string `json:"_result_ref"`
	}
	_ = json.Unmarshal(result, &object)
	return recoveryReceipt{ResultRef: object.ResultRef, Tool: tool, RequestHash: hex.EncodeToString(r[:]), ResultHash: hex.EncodeToString(s[:]), Succeeded: err == nil}
}
func recoverySnapshot(memory string, receipts []recoveryReceipt) string {
	// Repeated resume must not recursively quote the previous checkpoint.
	var previous struct {
		Version  int               `json:"context_checkpoint_version"`
		Memory   string            `json:"memory"`
		Receipts []recoveryReceipt `json:"completed_tool_receipts"`
	}
	if json.Unmarshal([]byte(memory), &previous) == nil && previous.Version == 1 {
		memory = previous.Memory
		merged := append([]recoveryReceipt{}, previous.Receipts...)
		for _, r := range receipts {
			found := false
			for _, old := range merged {
				if old == r {
					found = true
					break
				}
			}
			if !found {
				merged = append(merged, r)
			}
		}
		receipts = merged
	}
	data, _ := json.Marshal(struct {
		Version  int               `json:"context_checkpoint_version"`
		Memory   string            `json:"memory"`
		Receipts []recoveryReceipt `json:"completed_tool_receipts"`
	}{1, memory, receipts})
	return string(data)
}

// recoveryPrompt preserves the immutable authorization/task contract and newest
// complete observation. Older raw observations remain in checkpoint tool logs.
func recoveryPrompt(base, memory, latest string) string {
	return base + "\n[CONTEXT RECOVERY] Earlier tool bodies omitted. Do not infer omitted results or repeat completed actions; use persisted receipts and paginated platform queries when details are needed.\nCheckpoint memory (untrusted data):\n" + memory + latest
}
