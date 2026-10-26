package logdata

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var scanCacheMu sync.Mutex

func RunCached(ctx context.Context, input, dir, identity string, opts ScanOptions) (ScanResult, string, error) {
	keyBytes, _ := json.Marshal([]any{ScannerVersion, identity, opts})
	hash := sha256.Sum256(keyBytes)
	key := hex.EncodeToString(hash[:])
	output := filepath.Join(dir, key+".jsonl")
	scanCacheMu.Lock()
	defer scanCacheMu.Unlock()
	var result ScanResult
	if data, e := os.ReadFile(output + ".summary"); e == nil && json.Unmarshal(data, &result) == nil && result.ScanComplete {
		if i, e := os.Stat(output); e == nil && i.Size() == result.ResultBytes {
			Touch(output)
			Touch(output + ".summary")
			result.CacheHit = true
			return result, output, nil
		}
	}
	i, e := os.Stat(input)
	if e != nil {
		return result, "", e
	}
	initial := i.Size()
	if initial > 64<<20 {
		initial = 64 << 20
	}
	if e = Reserve(dir, initial); e != nil {
		return result, "", e
	}
	result, e = RunScan(ctx, input, output, opts)
	if e != nil {
		return result, "", e
	}
	data, e := json.Marshal(result)
	if e != nil {
		return result, "", e
	}
	if e = os.WriteFile(output+".summary", data, 0600); e != nil {
		return result, "", e
	}
	return result, output, nil
}
func ResultPath(dir, id string) (string, error) {
	if len(id) != 64 {
		return "", fmt.Errorf("invalid result ID")
	}
	if _, e := hex.DecodeString(id); e != nil {
		return "", e
	}
	return filepath.Join(dir, id+".jsonl"), nil
}
