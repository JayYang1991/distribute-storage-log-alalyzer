package ai

import (
	"errors"
	"strings"
	"testing"
)

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestExtractCriticalSpikesSortsAndPropagatesErr(t *testing.T) {
	logData := strings.Join([]string{
		"Time: 10:00:00",
		"Device r/s w/s await %util",
		"sda 1 1 600.0 96.0",
		"Time: 10:01:00",
		"Device r/s w/s await %util",
		"nvme0n1 1 1 3000.0 99.5",
	}, "\n")

	spikes, err := ExtractCriticalSpikesFromReader(strings.NewReader(logData), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spikes) != 1 || spikes[0].Device != "/dev/nvme0n1" || spikes[0].PeakValue != 3000.0 {
		t.Fatalf("expected highest spike nvme0n1 3000.0 first, got %+v", spikes)
	}

	if _, err := ExtractCriticalSpikesFromReader(failingReader{}, 5); err == nil {
		t.Fatal("expected reader error to be propagated")
	}
}
