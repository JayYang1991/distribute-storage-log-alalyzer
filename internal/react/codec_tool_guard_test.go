package react

import (
	"strings"
	"testing"
)

func TestRepairTruncatedJSONRefusesToolEnvelope(t *testing.T) {
	broken := `{"tool":{"name":"get_archive_version","include_files":true</parameter>`
	if repaired, wasTrunc := RepairTruncatedJSONDetailed(broken); len(repaired) > 0 || wasTrunc {
		t.Fatalf("expected RepairTruncatedJSONDetailed to refuse truncating tool envelope, got repaired=%q wasTrunc=%v", string(repaired), wasTrunc)
	}
	if extracted, wasTrunc := ExtractEnvelopeJSONDetailed(broken); wasTrunc || string(extracted) == `{"tool":{"name":"get_archive_version"}}` {
		t.Fatalf("expected ExtractEnvelopeJSONDetailed not to silently repair broken tool call, got %q (wasTrunc=%v)", string(extracted), wasTrunc)
	}
	if _, err := (&JSONEnvelopeCodec{}).Decode(broken); err == nil {
		t.Fatal("expected JSONEnvelopeCodec.Decode to reject broken tool envelope")
	}

	brokenTools := `{"tools":[{"name":"list_directory","path":"osd`
	if repaired, _ := RepairTruncatedJSONDetailed(brokenTools); len(repaired) > 0 {
		t.Fatalf("expected RepairTruncatedJSONDetailed to refuse truncating tools array envelope, got %q", string(repaired))
	}
}

func TestJSONEnvelopeCodecRejectsMalformedOrNamelessTools(t *testing.T) {
	codec := &JSONEnvelopeCodec{}

	if _, err := codec.Decode(`{"tool":{"path":"osd"}}`); err == nil || !strings.Contains(err.Error(), "missing tool.name") {
		t.Fatalf("expected missing tool.name error, got %v", err)
	}
	if _, err := codec.Decode(`{"tool":"not-an-object"}`); err == nil || !strings.Contains(err.Error(), "invalid tool call") {
		t.Fatalf("expected invalid tool call error, got %v", err)
	}
	if _, err := codec.Decode(`{"tools":[{"name":"list_directory"},{"path":"bad"}]}`); err == nil || !strings.Contains(err.Error(), "tools[1]") {
		t.Fatalf("expected explicit tools[1] error instead of silent drop, got %v", err)
	}
	if _, err := codec.Decode(`{"tools":[{"name":"list_directory"},"oops"]}`); err == nil || !strings.Contains(err.Error(), "tools[1]") {
		t.Fatalf("expected explicit tools[1] decode error, got %v", err)
	}
}
