package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"os"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/retrieval"
)

type LabeledSample struct {
	LogText          string   `json:"log_text"`
	ExpectedCardID   string   `json:"expected_card_id"`
	ExpectedCauseIDs []string `json:"expected_cause_ids"`
	Module           string   `json:"module,omitempty"`
}

type ModuleMetrics struct {
	TotalQueries    int     `json:"total_queries"`
	PositiveQueries int     `json:"positive_queries"`
	NegativeQueries int     `json:"negative_queries"`
	RecallAt1       float64 `json:"recall_at_1"`
	RecallAt5       float64 `json:"recall_at_5"`
	MRR             float64 `json:"mrr"`
}

type EvalReport struct {
	TotalQueries      int                      `json:"total_queries"`
	PositiveQueries   int                      `json:"positive_queries"`
	NegativeQueries   int                      `json:"negative_queries"`
	RecallAt1         float64                  `json:"recall_at_1"`
	RecallAt5         float64                  `json:"recall_at_5"`
	MRR               float64                  `json:"mrr"`
	CauseHitRate      float64                  `json:"cause_hit_rate"`
	FalsePositiveRate float64                  `json:"false_positive_rate"`
	DegradedRate      float64                  `json:"degraded_rate"`
	UncalibratedRate  float64                  `json:"uncalibrated_rate"`
	ByModule          map[string]ModuleMetrics `json:"by_module,omitempty"`
}

// RunEvaluation evaluates the retrieval engine on a labeled dataset.
func RunEvaluation(ctx context.Context, engine *retrieval.Engine, collectionName, datasetPath string) (*EvalReport, error) {
	f, err := os.Open(datasetPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var samples []LabeledSample
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if len(line) == 0 {
			continue
		}
		var s LabeledSample
		if err := json.Unmarshal([]byte(line), &s); err == nil {
			samples = append(samples, s)
		}
	}

	if len(samples) == 0 {
		return &EvalReport{}, nil
	}

	hitsAt1 := 0
	hitsAt5 := 0
	reciprocalRankSum := 0.0
	posQueries := 0
	negQueries := 0
	negFalsePositives := 0
	causeEvalCount := 0
	causeHits := 0
	degradedCount := 0
	matchedQueries := 0
	uncalibratedMatched := 0

	type modAcc struct {
		total  int
		pos    int
		neg    int
		hit1   int
		hit5   int
		mrrSum float64
	}
	modStats := make(map[string]*modAcc)

	for _, sample := range samples {
		modName := sample.Module
		if modName == "" {
			modName = "_default"
		}
		ma, ok := modStats[modName]
		if !ok {
			ma = &modAcc{}
			modStats[modName] = ma
		}
		ma.total++

		res, err := engine.Search(ctx, collectionName, retrieval.QueryInput{
			LogText: sample.LogText,
			Module:  sample.Module,
			TopK:    5,
		})
		if err != nil {
			if sample.ExpectedCardID != "" {
				posQueries++
				ma.pos++
			} else {
				negQueries++
				ma.neg++
			}
			continue
		}

		if res.Degraded {
			degradedCount++
		}
		if len(res.Matches) > 0 {
			matchedQueries++
			if res.Matches[0].MatchConfidence == "" || res.Matches[0].MatchConfidence == "uncalibrated" {
				uncalibratedMatched++
			}
		}

		if sample.ExpectedCardID == "" {
			// Negative sample: should not return a matched card
			negQueries++
			ma.neg++
			if res.Status == "matched" && len(res.Matches) > 0 {
				negFalsePositives++
			}
			continue
		}

		// Positive sample
		posQueries++
		ma.pos++

		rankFound := 0
		for rank, match := range res.Matches {
			if match.CardID == sample.ExpectedCardID {
				rankFound = rank + 1
				break
			}
		}

		if rankFound == 1 {
			hitsAt1++
			ma.hit1++
		}
		if rankFound >= 1 && rankFound <= 5 {
			hitsAt5++
			ma.hit5++
			rr := 1.0 / float64(rankFound)
			reciprocalRankSum += rr
			ma.mrrSum += rr
		}

		if len(sample.ExpectedCauseIDs) > 0 {
			causeEvalCount++
			if matchesExpectedCause(res.Matches, sample.ExpectedCauseIDs) {
				causeHits++
			}
		}
	}

	totalN := float64(len(samples))
	report := &EvalReport{
		TotalQueries:    len(samples),
		PositiveQueries: posQueries,
		NegativeQueries: negQueries,
		DegradedRate:    float64(degradedCount) / totalN,
		ByModule:        make(map[string]ModuleMetrics, len(modStats)),
	}

	if posQueries > 0 {
		posN := float64(posQueries)
		report.RecallAt1 = float64(hitsAt1) / posN
		report.RecallAt5 = float64(hitsAt5) / posN
		report.MRR = reciprocalRankSum / posN
	}
	if negQueries > 0 {
		report.FalsePositiveRate = float64(negFalsePositives) / float64(negQueries)
	}
	if causeEvalCount > 0 {
		report.CauseHitRate = float64(causeHits) / float64(causeEvalCount)
	}
	if matchedQueries > 0 {
		report.UncalibratedRate = float64(uncalibratedMatched) / float64(matchedQueries)
	}

	for modName, ma := range modStats {
		mm := ModuleMetrics{
			TotalQueries:    ma.total,
			PositiveQueries: ma.pos,
			NegativeQueries: ma.neg,
		}
		if ma.pos > 0 {
			mm.RecallAt1 = float64(ma.hit1) / float64(ma.pos)
			mm.RecallAt5 = float64(ma.hit5) / float64(ma.pos)
			mm.MRR = ma.mrrSum / float64(ma.pos)
		}
		report.ByModule[modName] = mm
	}

	return report, nil
}

// ExportFeedbackSample constructs a LabeledSample from human-reviewed query feedback.
func ExportFeedbackSample(logText, expectedCardID, module string) LabeledSample {
	return LabeledSample{
		LogText:        logText,
		ExpectedCardID: expectedCardID,
		Module:         module,
	}
}

func matchesExpectedCause(matches []retrieval.QueryMatch, expectedCauseIDs []string) bool {
	expectedSet := make(map[string]bool, len(expectedCauseIDs))
	for _, id := range expectedCauseIDs {
		expectedSet[id] = true
	}
	for _, m := range matches {
		if m.Card == nil {
			continue
		}
		rawCauses, ok := m.Card["candidate_causes"]
		if !ok || rawCauses == nil {
			continue
		}
		switch causes := rawCauses.(type) {
		case []interface{}:
			for _, item := range causes {
				if cm, ok := item.(map[string]interface{}); ok {
					if cid, ok := cm["cause_id"].(string); ok && expectedSet[cid] {
						return true
					}
				}
			}
		case []map[string]interface{}:
			for _, cm := range causes {
				if cid, ok := cm["cause_id"].(string); ok && expectedSet[cid] {
					return true
				}
			}
		}
	}
	return false
}
