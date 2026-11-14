package prompts

import _ "embed"

// DefaultAnalysisPrompt is the compiled-in default system prompt for log site analysis.
//
//go:embed analysis_v1.txt
var DefaultAnalysisPrompt string
