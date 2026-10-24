package model

// AgentSquad is administrator-owned routing configuration, not an access grant.
type AgentSquad struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	Instructions  string   `json:"instructions,omitempty"`
	MemberIDs     []string `json:"member_ids"`
	LeaderAgentID string   `json:"leader_agent_id"`
}

// SquadAssignment is a leader's next stage. Dependencies refer to request IDs
// within this batch; the Manager resolves and validates the DAG atomically.
type SquadAssignment struct {
	RequestID    string   `json:"request_id"`
	AgentID      string   `json:"agent_id"`
	Title        string   `json:"title"`
	Instructions string   `json:"instructions"`
	DependsOn    []string `json:"depends_on,omitempty"`
}
