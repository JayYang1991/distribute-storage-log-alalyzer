package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"strings"
	"testing"
)

func TestLongMemoryAdvertisesOmissionWithoutExtraEntries(t *testing.T) {
	j := newSquadFixture(t)
	r := squadClaim(t, j)
	i := Issue(j, r.IssueID)
	i.Memory = strings.Repeat("fact ", 3000)
	j.SquadMemory = []model.SquadMemoryEntry{{IssueID: i.ID, Revision: 1, Content: i.Memory}}
	task := MakeTask(j, *r)
	for _, v := range task.Squad.Tasks {
		if v.ID == i.ID && (!v.MemoryTruncated || !v.Truncated || v.MemoryOriginalBytes != len(i.Memory)) {
			t.Fatal("unmarked stage memory", v)
		}
	}
	if len(task.Squad.Memory) != 1 || !task.Squad.Memory[0].Truncated || task.Squad.Memory[0].OriginalBytes != len(i.Memory) || task.Squad.Memory[0].SourceHash != ContentHash(i.Memory) {
		t.Fatal("unmarked shared memory")
	}
	if task.Squad.MemoryHasMore {
		t.Fatal("content truncation confused with entry pagination")
	}
	if j.SquadMemory[0].Content != i.Memory {
		t.Fatal("source mutated")
	}
}
