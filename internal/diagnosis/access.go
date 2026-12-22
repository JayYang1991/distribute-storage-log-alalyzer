package diagnosis

import (
	"fmt"
	"regexp"
	"strings"

	"dist-log-analyzer/internal/model"
)

var mentionPattern = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_.])@([A-Za-z0-9][A-Za-z0-9_.-]{0,63})`)

// NormalizeVisibility validates and normalizes an agent/squad visibility level.
// Empty string defaults to "workspace".
func NormalizeVisibility(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "workspace":
		return "workspace", nil
	case "private":
		return "private", nil
	case "restricted":
		return "restricted", nil
	default:
		return "", fmt.Errorf("无效的可见性级别: %q（仅支持 workspace、private 或 restricted）", v)
	}
}

func isVisibilityBypassUser(u *model.User) bool {
	if u == nil {
		return false
	}
	return u.Role == model.RoleAdmin || u.HasPermission(model.PermDiagnosisManage)
}

func canAccessByVisibility(u *model.User, visibility, owner string, allowedUsers []string) bool {
	if u == nil || u.Status != "active" || u.Role == "guest" {
		return false
	}
	if isVisibilityBypassUser(u) {
		return true
	}
	vis, err := NormalizeVisibility(visibility)
	if err != nil {
		return false
	}
	switch vis {
	case "workspace":
		return true
	case "private":
		return owner != "" && u.Username == owner
	case "restricted":
		if owner != "" && u.Username == owner {
			return true
		}
		for _, name := range allowedUsers {
			if strings.TrimSpace(name) == u.Username {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// CanUserUseAgent checks whether u can view and dispatch tasks to agent a.
func CanUserUseAgent(u *model.User, a model.DiagnosisAgent) bool {
	return canAccessByVisibility(u, a.Visibility, a.Owner, a.AllowedUsers)
}

// CanUserUseSquad checks whether u can view and dispatch tasks to squad sq.
func CanUserUseSquad(u *model.User, sq model.AgentSquad) bool {
	return canAccessByVisibility(u, sq.Visibility, sq.Owner, sq.AllowedUsers)
}

// FilterDiagnosisConfigForUser returns a copy of cfg with Agents and Squads
// filtered to those visible to u. Administrators and PermDiagnosisManage
// holders see the full configuration unmodified.
func FilterDiagnosisConfigForUser(cfg model.DiagnosisConfig, u *model.User) model.DiagnosisConfig {
	if isVisibilityBypassUser(u) {
		return cfg
	}
	out := cfg
	filteredAgents := make([]model.DiagnosisAgent, 0, len(cfg.Agents))
	for _, a := range cfg.Agents {
		if CanUserUseAgent(u, a) {
			filteredAgents = append(filteredAgents, a)
		}
	}
	out.Agents = filteredAgents

	filteredSquads := make([]model.AgentSquad, 0, len(cfg.Squads))
	for _, sq := range cfg.Squads {
		if CanUserUseSquad(u, sq) {
			filteredSquads = append(filteredSquads, sq)
		}
	}
	out.Squads = filteredSquads
	return out
}

// SanitizeBlockingQuestions validates, trims, bounds, and assigns default IDs
// to interactive clarification questions submitted with a blocked result.
func SanitizeBlockingQuestions(qs []model.DiagnosisBlockingQuestion) []model.DiagnosisBlockingQuestion {
	if len(qs) == 0 {
		return nil
	}
	out := make([]model.DiagnosisBlockingQuestion, 0, minInt(len(qs), 8))
	seen := make(map[string]bool, 8)
	for _, q := range qs {
		if len(out) >= 8 {
			break
		}
		prompt := strings.TrimSpace(boundedText(strings.TrimSpace(q.Prompt), 500))
		if prompt == "" {
			continue
		}
		id := strings.TrimSpace(boundedText(strings.TrimSpace(q.ID), 40))
		if id == "" || seen[id] {
			id = fmt.Sprintf("Q%d", len(out)+1)
			for suffix := 2; seen[id]; suffix++ {
				id = fmt.Sprintf("Q%d_%d", len(out)+1, suffix)
			}
		}
		seen[id] = true
		var opts []string
		optSeen := make(map[string]bool, len(q.Options))
		for _, opt := range q.Options {
			if len(opts) >= 10 {
				break
			}
			trimmed := strings.TrimSpace(boundedText(strings.TrimSpace(opt), 200))
			if trimmed == "" || optSeen[trimmed] {
				continue
			}
			optSeen[trimmed] = true
			opts = append(opts, trimmed)
		}
		out = append(out, model.DiagnosisBlockingQuestion{
			ID:          id,
			Prompt:      prompt,
			Options:     opts,
			AllowCustom: q.AllowCustom || len(opts) == 0,
			MultiSelect: q.MultiSelect,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ExtractMentions returns unique @username mentions from free text while
// ignoring email addresses like foo@bar.com.
func ExtractMentions(content string) []string {
	matches := mentionPattern.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		name := strings.TrimRight(m[1], ".-")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// NormalizeA2APolicy validates and normalizes an agent-to-agent invocation policy.
// Empty string defaults to "any_agent" for full backward compatibility.
func NormalizeA2APolicy(p string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", "any_agent":
		return "any_agent", nil
	case "disabled":
		return "disabled", nil
	case "squad_leaders":
		return "squad_leaders", nil
	case "specific_agents":
		return "specific_agents", nil
	default:
		return "", fmt.Errorf("无效的 A2A 调用策略: %q（仅支持 any_agent、squad_leaders、specific_agents 或 disabled）", p)
	}
}

// CanAgentInvokeAgent evaluates whether caller is permitted to invoke target
// according to target's A2A policy. Legacy unset policies allow shared-agent
// reuse across distinct component issues; explicit policies reject self-invocation.
func CanAgentInvokeAgent(caller, target model.DiagnosisAgent, callerIsSquadLeader bool) (bool, string) {
	explicit := strings.TrimSpace(target.A2APolicy) != ""
	if explicit && caller.ID != "" && caller.ID == target.ID {
		return false, "self_invocation_not_allowed"
	}
	policy, err := NormalizeA2APolicy(target.A2APolicy)
	if err != nil {
		return false, "invalid_a2a_policy"
	}
	switch policy {
	case "disabled":
		return false, "a2a_disabled"
	case "squad_leaders":
		if !callerIsSquadLeader {
			return false, "caller_not_squad_leader"
		}
		return true, ""
	case "specific_agents":
		for _, allowed := range target.AllowedCallerAgents {
			if strings.TrimSpace(allowed) == caller.ID && caller.ID != "" {
				return true, ""
			}
		}
		return false, "caller_not_in_allowlist"
	default:
		return true, ""
	}
}

// ValidateAgentMCPServers validates per-agent managed MCP server definitions.
func ValidateAgentMCPServers(servers []model.AgentMCPServer) error {
	if len(servers) > 16 {
		return fmt.Errorf("mcp_servers supports at most 16 entries")
	}
	seen := make(map[string]bool, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		if !mcpServerNamePattern.MatchString(name) {
			return fmt.Errorf("invalid MCP server name %q", s.Name)
		}
		if seen[name] {
			return fmt.Errorf("duplicate MCP server name %q", name)
		}
		seen[name] = true
		transport := strings.ToLower(strings.TrimSpace(s.Transport))
		if transport == "" {
			transport = "stdio"
		}
		switch transport {
		case "stdio":
			cmd := strings.TrimSpace(s.Command)
			if cmd == "" || strings.ContainsAny(cmd, "\r\n\x00") {
				return fmt.Errorf("MCP server %q requires a valid command", name)
			}
			if len(s.Args) > 32 {
				return fmt.Errorf("MCP server %q args exceeds 32 entries", name)
			}
		case "http", "sse":
			u := strings.ToLower(strings.TrimSpace(s.URL))
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				return fmt.Errorf("MCP server %q requires an http:// or https:// URL", name)
			}
		default:
			return fmt.Errorf("MCP server %q has unsupported transport %q", name, s.Transport)
		}
		for k := range s.Env {
			upper := strings.ToUpper(strings.TrimSpace(k))
			if upper == "" || strings.HasPrefix(upper, "DIAGNOSIS_") || strings.HasPrefix(upper, "AGENT_CLI_") {
				return fmt.Errorf("MCP server %q env key %q is forbidden", name, k)
			}
		}
	}
	return nil
}
