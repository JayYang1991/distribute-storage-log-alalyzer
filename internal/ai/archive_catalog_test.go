package ai

import (
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestWorkerCatalogPathsAndActionValidation(t *testing.T) {
	// A coincidental local directory must never validate a Worker's files.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "local-only.log"), []byte("not a Worker file"), 0600); err != nil {
		t.Fatal(err)
	}
	real := "storage-node-01/var/log/iostat.log"
	idx := BuildArchiveNodeIndexFromFiles([]*model.LogFileItem{
		{RelativePath: real, Size: 1024},
		{RelativePath: "../escape.log"},
		{RelativePath: "/absolute.log"},
		{RelativePath: "node-01/data.log.lidx"},
		{RelativePath: "storage-node-02", IsDirectory: true},
		nil,
	})
	if len(idx.AllFiles) != 1 || idx.AllFiles[0] != real || len(idx.NodeFiles["storage-node-01"]) != 1 {
		t.Fatalf("invalid authoritative index: %+v", idx)
	}
	archive := &model.LogArchive{ID: "remote", ExtractPath: root, StorageNodeID: "worker", StorageNodeIP: "127.0.0.1", StorageNodePort: 1234}
	co := NewCopilotOrchestrator(nil, nil)
	raw := "```action_proposal\n" + `{"type":"open_charts","params":{"target_files":["storage-node-01/var/log/iostat.log","local-only.log","../escape.log"]}}` + "\n```"
	proposal := co.ExtractAndValidateAction("run", archive, idx, raw, "查看图表")
	if proposal == nil || len(proposal.Params.TargetFiles) != 1 || proposal.Params.TargetFiles[0] != real {
		t.Fatalf("action used Manager filesystem instead of Worker catalog: %+v", proposal)
	}
}
