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

type EvalReport struct {
	TotalQueries     int     `json:"total_queries"`
	RecallAt1        float64 `json:"recall_at_1"`
	RecallAt5        float64 `json:"recall_at_5"`
	MRR              float64 `json:"mrr"`
	DegradedRate     float64 `json:"degraded_rate"`
	UncalibratedRate float64 `json:"uncalibrated_rate"`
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

	for _, sample := range samples {
		res, err := engine.Search(ctx, collectionName, retrieval.QueryInput{
			LogText: sample.LogText,
			TopK:    5,
		})
		if err != nil || len(res.Matches) == 0 {
			continue
		}

		rankFound := 0
		for rank, match := range res.Matches {
			if sample.ExpectedCardID != "" && match.CardID == sample.ExpectedCardID {
				rankFound = rank + 1
				break
			}
		}

		if rankFound == 1 {
			hitsAt1++
		}
		if rankFound >= 1 && rankFound <= 5 {
			hitsAt5++
			reciprocalRankSum += 1.0 / float64(rankFound)
		}
	}

	n := float64(len(samples))
	return &EvalReport{
		TotalQueries:     len(samples),
		RecallAt1:        float64(hitsAt1) / n,
		RecallAt5:        float64(hitsAt5) / n,
		MRR:              reciprocalRankSum / n,
		DegradedRate:     0.0,
		UncalibratedRate: 1.0,
	}, nil
}
