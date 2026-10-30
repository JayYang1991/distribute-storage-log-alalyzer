package aicontext

// Budget is the complete accounting contract used before an adapter sends a request.
// Estimated identifies counts that cannot account for a provider's hidden template.
type Budget struct {
	Window    int  `json:"window"`
	System    int  `json:"system"`
	Input     int  `json:"input"`
	Output    int  `json:"output"`
	Reserve   int  `json:"reserve"`
	Estimated bool `json:"estimated"`
}

func (b Budget) Total() int { return b.System + b.Input + b.Output + b.Reserve }
func (b Budget) Fits() bool {
	return b.Window > 0 && b.System >= 0 && b.Input >= 0 && b.Output > 0 && b.Reserve >= 0 && b.System <= b.Window && b.Input <= b.Window-b.System && b.Output <= b.Window-b.System-b.Input && b.Reserve <= b.Window-b.System-b.Input-b.Output
}
func (b Budget) RemainingInput() int {
	n := b.Window - b.System - b.Output - b.Reserve
	if n < 0 {
		return 0
	}
	return n
}
