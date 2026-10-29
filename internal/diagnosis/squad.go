package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const maxSquadIssues = 96
const maxSquadRounds = 16

func ValidateSquads(cfg model.DiagnosisConfig) error {
	if len(cfg.Squads) > 64 {
		return errors.New("最多配置 64 个小队")
	}
	agents := map[string]bool{}
	for _, a := range cfg.Agents {
		agents[a.ID] = true
	}
	seen := map[string]bool{}
	for _, s := range cfg.Squads {
		if strings.TrimSpace(s.ID) == "" || len(s.ID) > 80 || seen[s.ID] || strings.TrimSpace(s.Name) == "" || len(s.Name) > 100 || len(s.Description) > 2000 || len(s.Instructions) > 16000 {
			return errors.New("小队 ID 必须唯一且名称必填，配置不能超过长度限制")
		}
		seen[s.ID] = true
		members := map[string]bool{}
		if len(s.MemberIDs) == 0 || len(s.MemberIDs) > 32 {
			return errors.New("小队需要 1..32 个智能体成员")
		}
		for _, id := range s.MemberIDs {
			if !agents[id] || members[id] {
				return fmt.Errorf("小队 %s 引用了不存在或重复的智能体 %s", s.ID, id)
			}
			members[id] = true
		}
		if !members[s.LeaderAgentID] {
			return fmt.Errorf("小队 %s 的默认接收智能体必须属于小队", s.ID)
		}
		if s.WorkflowType != "" && s.WorkflowType != "generic" && s.WorkflowType != "diagnostic" {
			return fmt.Errorf("小队 %s 的工作流模式只能为 generic 或 diagnostic", s.ID)
		}
		if s.DiagnosticCfg != nil {
			if s.DiagnosticCfg.ClockSkewToleranceSec < 0 || s.DiagnosticCfg.ClockSkewToleranceSec > 300 {
				return fmt.Errorf("小队 %s 的时钟偏差容忍度必须在 0..300 秒之间", s.ID)
			}
		}
	}
	return nil
}

func NewSquadJob(owner, title, description, squadID string, cfg model.DiagnosisConfig) (*model.DiagnosisJob, error) {
	return NewSquadJobWithArchive(owner, title, description, squadID, "", cfg)
}

// NewSquadJobWithArchive opts into the selected archive and snapshots only the
// participating agents' component bindings. Generic squads keep no file access.
func NewSquadJobWithArchive(owner, title, description, squadID, archiveID string, cfg model.DiagnosisConfig) (*model.DiagnosisJob, error) {
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	description = strings.TrimSpace(description)
	if title == "" || len(title) > 200 || len(description) > 32000 {
		return nil, errors.New("任务标题必填（最多 200 字节），说明最多 32000 字节")
	}
	var squad *model.AgentSquad
	for _, s := range cfg.Squads {
		if s.ID == squadID {
			copy := s
			squad = &copy
			break
		}
	}
	if squad == nil {
		return nil, errors.New("请选择已配置的小队")
	}
	if squad.EffectiveWorkflowType() == "diagnostic" && archiveID == "" {
		return nil, errors.New("专业日志诊断流程小队必须关联具体的日志归档")
	}
	// Detach slices and maps so later config edits cannot alter an active workflow.
	data, _ := json.Marshal(cfg)
	var snapshot model.DiagnosisConfig
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return nil, err
	}
	for _, s := range snapshot.Squads {
		if s.ID == squadID {
			copy := s
			squad = &copy
			break
		}
	}
	members := []model.DiagnosisAgent{}
	skillIDs := map[string]bool{}
	for _, a := range snapshot.Agents {
		if containsString(squad.MemberIDs, a.ID) {
			members = append(members, a)
			for _, id := range a.SkillIDs {
				skillIDs[id] = true
			}
		}
	}
	skills := []model.DiagnosisSkill{}
	for _, s := range snapshot.Skills {
		if skillIDs[s.ID] {
			skills = append(skills, s)
		}
	}
	snapshot.Agents = members
	snapshot.Skills = skills
	snapshot.Squads = []model.AgentSquad{*squad}
	bindings := snapshot.Bindings
	snapshot.Bindings = nil
	if archiveID != "" {
		for _, binding := range bindings {
			if !containsString(squad.MemberIDs, binding.AgentID) {
				continue
			}
			if !containsString(squad.MemberIDs, binding.FallbackAgentID) {
				binding.FallbackAgentID = ""
			}
			snapshot.Bindings = append(snapshot.Bindings, binding)
		}
	}
	snapshot.GeneralAgentID = ""
	snapshot.SREAgentID = squad.LeaderAgentID
	now := time.Now().UTC()
	j := &model.DiagnosisJob{ID: ID("task-"), Kind: "squad", ArchiveID: archiveID, Acceptance: &model.SquadAcceptance{Version: 1, Status: "planning"}, Owner: owner, Symptom: title, TaskDescription: description, Squad: squad, Config: snapshot, CreatedAt: now}
	root := model.DiagnosisIssue{ID: ID("issue-"), Kind: "root", Title: title, Question: description, AgentID: squad.LeaderAgentID, Status: "in_progress", Phase: "squad_workflow"}
	leader := model.DiagnosisIssue{ID: ID("issue-"), ParentID: root.ID, Kind: "squad_leader", Title: "生成并固化任务验收标准", Question: description, AgentID: squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now}
	j.Issues = []model.DiagnosisIssue{root, leader}
	Event(j, root.ID, "squad.created", "任务已交给默认接收智能体；由其决定分派与后续流程")
	return j, nil
}

func squadTerminal(status string) bool {
	return status == "done" || status == "failed" || status == "cancelled"
}

func squadReady(j *model.DiagnosisJob, i *model.DiagnosisIssue) bool {
	for _, id := range i.Dependencies {
		dep := Issue(j, id)
		if dep == nil {
			return false
		}
		if i.Kind == "squad_leader" {
			if !squadTerminal(dep.Status) {
				return false
			}
		} else if dep.Status != "done" {
			return false
		}
	}
	return true
}

type SquadTaskView struct {
	ID           string   `json:"id"`
	AgentID      string   `json:"agent_id"`
	Kind         string   `json:"kind"`
	Title        string   `json:"title"`
	Instructions string   `json:"instructions,omitempty"`
	Status       string   `json:"status"`
	Dependencies []string `json:"dependencies,omitempty"`
	Summary      string   `json:"summary,omitempty"`
	Report       string   `json:"report,omitempty"`
	Error        string   `json:"error,omitempty"`
	Truncated    bool     `json:"truncated,omitempty"`
	EvidenceIDs  []string `json:"evidence_ids,omitempty"`
}

type SquadContext struct {
	Acceptance      *model.SquadAcceptance   `json:"acceptance,omitempty"`
	Discussion      []model.DiagnosisMessage `json:"discussion,omitempty"`
	ID              string                   `json:"id"`
	Name            string                   `json:"name"`
	LeaderAgentID   string                   `json:"leader_agent_id"`
	WorkflowType    string                   `json:"workflow_type,omitempty"`
	Instructions    string                   `json:"instructions,omitempty"`
	TaskDescription string                   `json:"task_description"`
	Members         []model.DiagnosisAgent   `json:"members"`
	Tasks           []SquadTaskView          `json:"tasks"`
	RoundLimit      int                      `json:"round_limit"`
}

func SquadToolCatalog() []ToolDefinition {
	return []ToolDefinition{
		{Name: "list_tools", Description: "List tools available for this general squad workflow.", Parameters: map[string]string{}},
		{Name: "list_squad_members", Description: "Read the authorized squad roster; membership grants no extra permissions.", Parameters: map[string]string{}},
		{Name: "read_squad_discussion", Description: "Read authorized stage discussion messages with full content, 12 per page.", Parameters: map[string]string{"after_sequence": "optional sequence cursor, default 0; follow next_sequence while has_more"}},
		{Name: "post_squad_message", Description: "Post a progress update or question to this stage discussion. Does not dispatch work or change workflow status.", Parameters: map[string]string{"summary": "required message text, at most 4000 bytes"}},
		{Name: "read_squad_tasks", Description: "Read workflow stage status and results. Only the leader delegates through result.assignments.", Parameters: map[string]string{"offset": "0-based task offset, default 0; returns one complete stage deliverable per page"}},
	}
}

func MakeSquadTask(j *model.DiagnosisJob, r model.DiagnosisRun, t Task) Task {
	t.Kind = "squad"
	t.Tools = SquadTaskToolCatalog(j, Issue(j, r.IssueID))
	configureSquadLogInputs(j, Issue(j, r.IssueID), &t)
	t.HumanGuidance = nil
	i := Issue(j, r.IssueID)
	for _, ev := range j.Evidence {
		if IsFileAllowedForIssue(j, i, ev.File) {
			t.Evidence = append(t.Evidence, ev)
		}
	}
	for _, g := range j.HumanGuidance {
		if i.Kind == "squad_leader" || g.IssueID == "" || g.IssueID == j.Issues[0].ID || g.IssueID == i.ID || containsString(i.Dependencies, g.IssueID) {
			t.HumanGuidance = append(t.HumanGuidance, g)
		}
	}
	if i.Kind == "squad_leader" && j.Acceptance != nil && len(j.Acceptance.Criteria) == 0 {
		firstTurnGuidance := model.DiagnosisHumanGuidance{
			Author:    "System Protocol Gate",
			Content:   "【首轮任务契约 / FIRST TURN CONTRACT】当前为任务规划首轮，尚未固化验收标准。队长必须且仅能输出 workflow_action='plan' 并定义 1..12 条具体的 acceptance_criteria。严禁在此轮直接生成 assignments 分派任务或使用 workflow_action='complete'。标准固化后平台会自动调度下一轮由你进行分派。\n\n请直接输出单个标准 JSON 报文（严禁附加多余文本说明，严禁在对象或数组最后一项末尾保留多余逗号）：\n{\"result\":{\"summary\":\"简述拟定的验收标准\",\"workflow_action\":\"plan\",\"acceptance_criteria\":[{\"id\":\"C1\",\"description\":\"具体可观察的目标\",\"verification\":\"具体验证方法与依据\"}],\"memory\":\"记录规划状态\"}}",
			CreatedAt: time.Now(),
		}
		t.HumanGuidance = append([]model.DiagnosisHumanGuidance{firstTurnGuidance}, t.HumanGuidance...)
	}
	sc := &SquadContext{Acceptance: j.Acceptance, ID: j.Squad.ID, Name: j.Squad.Name, LeaderAgentID: j.Squad.LeaderAgentID, WorkflowType: j.EffectiveWorkflowType(), TaskDescription: j.TaskDescription, RoundLimit: maxSquadRounds}
	if i.Kind == "squad_leader" {
		sc.Instructions = j.Squad.Instructions
	}
	// The roster conveys role descriptions, not runtime credentials or unrelated agents.
	for _, a := range j.Config.Agents {
		sc.Members = append(sc.Members, model.DiagnosisAgent{ID: a.ID, Name: a.Name, Instructions: boundedText(a.Instructions, 2000)})
	}
	for _, stage := range j.Issues {
		if stage.Kind == "root" {
			continue
		}
		// Members see only their own stage and prerequisite deliverables.
		if i.Kind != "squad_leader" && stage.ID != i.ID && !containsString(i.Dependencies, stage.ID) {
			continue
		}
		v := SquadTaskView{ID: stage.ID, AgentID: stage.AgentID, Kind: stage.Kind, Title: stage.Title, Instructions: boundedText(stage.Question, 32000), Status: stage.Status, Dependencies: stage.Dependencies, Error: stage.Error}
		var stageEvIDs []string
		for _, ev := range j.Evidence {
			if ev.IssueID == stage.ID && ev.ID != "" {
				stageEvIDs = append(stageEvIDs, ev.ID)
			}
		}
		v.EvidenceIDs = stageEvIDs
		if stage.Result != nil {
			v.Summary = boundedText(stage.Result.Summary, 8000)
			v.Report = boundedText(stage.Result.Report, 1280000)
		}
		if len(sc.Tasks) >= 32 && !containsString(i.Dependencies, stage.ID) {
			v.Report = ""
			v.Instructions = ""
			v.Summary = boundedText(v.Summary, 500)
		}
		v.Truncated = v.Instructions != stage.Question
		if stage.Result != nil {
			v.Truncated = v.Truncated || v.Report != stage.Result.Report || v.Summary != stage.Result.Summary
		}
		sc.Tasks = append(sc.Tasks, v)
	}
	sc.Discussion = SquadDiscussion(j, i)
	t.Squad = sc
	return t
}

const squadExecutorInstructions = `AUTOMATIC ACCEPTANCE CONTRACT: When task.squad.acceptance exists and criteria is empty, your FIRST leader turn must generate 1..12 concrete, observable acceptance criteria from the original goal, inputs and delivery requirements. Return workflow_action="plan", summary, memory, and acceptance_criteria:[{"id":"C1","description":"specific required outcome","verification":"how to verify it and what evidence is needed"}]. Do not dispatch or deliver on that turn. Include coverage of the requested deliverable, correctness, constraints and verification as appropriate; do not invent unrelated scope. The platform freezes these criteria for this task. If the goal is too ambiguous to define meaningful criteria, return blocked with a focused clarification instead of silently weakening the goal. No additional user configuration or mandatory approval is required for a clear goal.
On all subsequent turns, use the frozen criteria to guide assignments and verification. Never replace, remove or lower criteria. Each criterion is required. To finish, include report and acceptance_checks for EVERY criterion: [{"criterion_id":"C1","status":"passed|failed|unknown","reason":"specific verification finding","evidence_issue_ids":["exact completed stage ID"],"evidence_ids":["exact platform evidence ID (optional, auto-linked from referenced stages)"]}]. Only passed checks with nonempty reasons and actual report-bearing stage references can pass the platform gate. Reference your current leader issue ID only when your own nonempty report contains the verifiable deliverable/check evidence. For delegated work, cite completed member/leader stages with recorded reports; failed/pending/cancelled stages cannot be passing evidence. The platform binds references to report hashes. A claim is not a test: never claim to have executed a check you did not run. Use independent verification when useful. If any item failed or cannot be verified, dispatch repair/verification work or return blocked (for unresolvable human intervention only); do not declare complete. Include partial acceptance_checks on dispatch/blocked to record progress. Standards may only be generated once; a changed goal needs a new task. Legacy tasks without an acceptance field retain their original protocol.
You are executing a general-purpose squad workflow, not necessarily a diagnosis.
Use task.kind, task.issue, task.squad and your expert role. The squad's leader_agent_id receives the original task first and exclusively controls dispatch and stage transitions. Squad instructions apply to the leader only. Members execute their assigned question and return a deliverable. Membership does not grant filesystem, network, credential or deployment permissions; use only the permissions and tools of your configured runtime. Use skills available in this task.
Return exactly one JSON envelope: {"result":{"summary":"short outcome","memory":"continuation notes","report":"deliverable text","workflow_action":"plan|complete|dispatch|blocked","assignments":[]}} or {"tool":{"name":"read_squad_tasks"},"memory":"notes"}.
For first-turn plan: {"result":{"summary":"plan summary","memory":"continuation notes","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"required outcome","verification":"verification method"}]}}.
LEADER: choose workflow_action=dispatch and a nonempty assignments array to create the next stage. Each assignment: {"request_id":"unique-stage-key","agent_id":"exact roster ID","title":"task title","instructions":"concrete acceptance criteria and context","depends_on":[]}. Dependencies reference request_id values in this same batch and must form an acyclic graph. Dispatch only to squad members. Do not perform another turn or poll after dispatch: return the result and stop; the Manager releases your slot, executes the stage, then queues a fresh leader turn after every child is terminal. You then inspect results (including failed children), decide the next stage, revise work, or deliver with workflow_action=complete. Never claim the parent delivered merely because you dispatched. Use workflow_action=blocked with a clear summary only if human intervention is strictly required. Limits: 16 leader rounds, 16 assignments per stage, 96 total workflow nodes. Do not assume all members must be activated.
MEMBER: perform only the assigned stage; return workflow_action=complete, or blocked if you cannot proceed. Do not dispatch other agents or close the parent's workflow. Provide reusable output in report; task-local files are cleaned at run end and are not shared with other stages. report and prerequisite reports are the handoff mechanism. Do not invent log evidence or diagnosis verdicts for general tasks.
Completed task stage deliverables are provided in full in task.squad.tasks (up to 1,280,000 characters). Do not declare truncated or return workflow_action=blocked merely to request full reports when reports are already present. workflow_action=blocked is strictly reserved for external blockers requiring human intervention (such as missing archives or contradictory requirements). If additional details or pagination are ever needed, use read_squad_tasks or dispatch a verification stage. Tools advertised in task.tools are authoritative. Archive log tools are available ONLY when task.archive_id is present and listed in task.tools; each member is restricted to its own configured components, while the leader may coordinate the union of the squad's configured components. Authorized files up to the automatic prefetch budget are prepared under $TASK_INPUTS (inputs/); verify list_local_inputs and the preflight console, because skipped/failed files are not local. Use explicit platform analysis/materialization tools for remaining files. A generic task without an archive has no archive access. Use post_squad_message for stage progress and questions; comments never route work automatically. Delegation happens atomically when the Manager accepts the leader's result.`

const squadLeaderExecutorInstructions = squadExecutorInstructions

const squadMemberExecutorInstructions = `You are an expert member of a general-purpose squad workflow executing an assigned stage.
Your leader coordinates the workflow and manages acceptance criteria for the entire task.
As a squad member:
1. Focus exclusively on executing your assigned question and instructions (found in task.issue.question).
2. Use tools advertised in task.tools and skills available in this task to gather evidence, perform analysis, or generate results.
3. Deliver your work clearly and thoroughly in the report field. Task-local files are cleaned at run end and not shared; the report is your permanent deliverable to the leader and the platform.
4. When done, return exactly one JSON envelope:
   {"result":{"summary":"concise summary of outcome","memory":"notes for context","report":"detailed deliverable and findings","workflow_action":"complete"}}
5. If and only if you encounter an external blocker strictly requiring human intervention (such as missing archives or contradictory requirements), return:
   {"result":{"summary":"reason for blocker","memory":"notes","report":"partial progress","workflow_action":"blocked"}}

IMPORTANT MEMBER CONSTRAINTS:
- You are a squad member, NOT the squad leader.
- Do NOT generate acceptance_criteria or acceptance_checks (these belong exclusively to the leader).
- Do NOT output workflow_action="plan" or "dispatch" (only the leader plans and dispatches).
- Do NOT include assignments (only the leader dispatches to members).
- Return workflow_action="complete" when your stage is finished. The platform will automatically submit your report to the leader for review.
- Task-local files are cleaned at run end and are not shared with other stages. The report field is your primary handoff mechanism.
- Tools advertised in task.tools are authoritative. Archive log tools are available ONLY when task.archive_id is present and listed in task.tools; each member is restricted to its own configured components. Authorized files up to the automatic prefetch budget are prepared under $TASK_INPUTS (inputs/); verify list_local_inputs and the preflight console, because skipped/failed files are not local. A generic task without an archive has no archive access. Use post_squad_message for stage progress and questions.`


func isSquadFalseTruncationBlockedFinding(summary, memory, report string) bool {
	combined := strings.ToLower(summary + " " + memory + " " + report)
	indicators := []string{
		"截断",
		"truncated",
		"读取完整报告",
		"获取完整报告",
		"查看完整报告",
		"完整报告",
		"read_squad_tasks",
	}
	for _, ind := range indicators {
		if strings.Contains(combined, ind) {
			return true
		}
	}
	return false
}

func checkSquadFalseTruncationBlocked(j *model.DiagnosisJob, i *model.DiagnosisIssue, f *model.DiagnosisFinding) error {
	if i.Kind != "squad_leader" || f.WorkflowAction != "blocked" {
		return nil
	}
	if !isSquadFalseTruncationBlockedFinding(f.Summary, f.Memory, f.Report) {
		return nil
	}
	hasAvailableReport := false
	for _, stage := range j.Issues {
		if stage.Kind != "root" && stage.ID != i.ID && stage.Status == "done" && stage.Result != nil && strings.TrimSpace(stage.Result.Report) != "" {
			hasAvailableReport = true
			break
		}
	}
	if hasAvailableReport {
		return errors.New("阶段交付报告已在平台完整记录（详见任务上下文及 task.squad.tasks）。严禁因报告截断返回 blocked 中断任务！请直接在当前会话中依据交付报告核对验收标准并决定 complete 或 dispatch 补充阶段")
	}
	return nil
}

func validateSquadResult(j *model.DiagnosisJob, i *model.DiagnosisIssue, f *model.DiagnosisFinding) error {
	if strings.TrimSpace(f.Summary) == "" || strings.TrimSpace(f.Memory) == "" || len(f.Summary) > 32000 || len(f.Memory) > 64000 || len(f.Report) > 1280000 {
		return errors.New("小队结果需要 summary 和 memory，并符合内容长度限制")
	}
	if f.WorkflowAction != "complete" && f.WorkflowAction != "dispatch" && f.WorkflowAction != "blocked" && f.WorkflowAction != "plan" {
		return errors.New("workflow_action 必须为 plan、complete、dispatch 或 blocked")
	}
	if len(f.Followups) > 0 {
		return errors.New("通用小队不能调用诊断互证流程")
	}
	if f.WorkflowAction != "dispatch" && len(f.Assignments) > 0 {
		return errors.New("只有 dispatch 结果可包含 assignments")
	}
	if i.Kind != "squad_leader" && (len(f.Assignments) > 0 || f.WorkflowAction == "dispatch") {
		return errors.New("只有小队默认接收智能体可以分发任务")
	}
	if err := checkSquadFalseTruncationBlocked(j, i, f); err != nil {
		return err
	}
	if err := validateSquadAcceptance(j, i, f); err != nil {
		return err
	}
	if f.WorkflowAction != "dispatch" {
		return nil
	}
	if len(f.Assignments) == 0 || len(f.Assignments) > 16 || len(j.Issues)+len(f.Assignments)+1 > maxSquadIssues {
		return errors.New("小队阶段任务数超限或 assignments 为空")
	}
	rounds := 0
	for _, stage := range j.Issues {
		if stage.Kind == "squad_leader" {
			rounds++
		}
	}
	if rounds >= maxSquadRounds {
		return errors.New("小队已达到 16 轮流程上限，请交付结果或请求人工处理")
	}
	byKey := map[string]model.SquadAssignment{}
	for _, a := range f.Assignments {
		if strings.TrimSpace(a.RequestID) == "" || len(a.RequestID) > 80 || !containsString(j.Squad.MemberIDs, a.AgentID) || strings.TrimSpace(a.Title) == "" || len(a.Title) > 200 || strings.TrimSpace(a.Instructions) == "" || len(a.Instructions) > 16000 {
			return errors.New("分派必须提供有效 request_id、小队成员、标题及具体任务说明")
		}
		if _, ok := byKey[a.RequestID]; ok {
			return errors.New("重复的分派 request_id")
		}
		byKey[a.RequestID] = a
	}
	state := map[string]int{}
	var visit func(string) error
	visit = func(key string) error {
		if state[key] == 1 {
			return errors.New("小队阶段依赖形成循环")
		}
		if state[key] == 2 {
			return nil
		}
		a, ok := byKey[key]
		if !ok {
			return errors.New("阶段依赖只能引用本批次的 request_id")
		}
		state[key] = 1
		deps := map[string]bool{}
		for _, dep := range a.DependsOn {
			if deps[dep] {
				return errors.New("重复的阶段依赖")
			}
			deps[dep] = true
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[key] = 2
		return nil
	}
	for key := range byKey {
		if err := visit(key); err != nil {
			return err
		}
	}
	return nil
}

// CompleteSquad validates before mutation, is lease-fenced and idempotent. Only
// this path can create child work and wake the leader after the stage barrier.
func CompleteSquad(j *model.DiagnosisJob, runID, runtime string, f model.DiagnosisFinding, revision int, now time.Time) error {
	for n := range f.AcceptanceChecks {
		f.AcceptanceChecks[n].EvidenceHashes = nil
	}
	data, _ := json.Marshal(f)
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	for _, old := range j.Runs {
		if old.ID == runID && old.RuntimeID == runtime && old.Status == "succeeded" {
			if old.ResultHash == hash {
				return nil
			}
			return ErrConflict
		}
	}
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	i := Issue(j, r.IssueID)
	if i.MemoryRevision != revision {
		return ErrConflict
	}
	if err = validateSquadResult(j, i, &f); err != nil {
		return err
	}
	id := i.ID
	applySquadAcceptance(j, i, &f)
	r.Status = "succeeded"
	r.CompletedAt = now
	r.ResultHash = hash
	i.Result = &f
	i.Memory = f.Memory
	i.MemoryRevision++
	i.Status = "done"
	i.Phase = "completed"
	if i.Kind == "squad_leader" {
		switch f.WorkflowAction {
		case "plan":
			j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "依据验收标准组织任务执行", AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now})
			j.Issues[0].Phase = "acceptance_planned"
			Event(j, id, "squad.acceptance_planned", "队长已生成验收标准，后续执行和交付必须满足全部条目")
		case "dispatch":
			ids := map[string]string{}
			for _, a := range f.Assignments {
				ids[a.RequestID] = ID("issue-")
			}
			deps := []string{}
			hasPriorMembers := false
			for _, stage := range j.Issues {
				if stage.Kind == "squad_member" {
					hasPriorMembers = true
					break
				}
			}
			for _, a := range f.Assignments {
				child := model.DiagnosisIssue{ID: ids[a.RequestID], ParentID: id, Kind: "squad_member", AgentID: a.AgentID, Title: a.Title, Question: a.Instructions, Status: "todo", Phase: "queued", QueuedAt: now, RequestKey: a.RequestID}
				for _, dep := range a.DependsOn {
					child.Dependencies = append(child.Dependencies, ids[dep])
				}
				j.Issues = append(j.Issues, child)
				deps = append(deps, child.ID)
				squadMessage(j, id, child.ID, child.ID, j.Squad.LeaderAgentID, "", "dispatch", a.Title+"\n"+a.Instructions, now)
				if hasPriorMembers {
					Event(j, child.ID, "squad.rectification_dispatched", fmt.Sprintf("整改任务 [%s] 已分派至 %s: %s", a.RequestID, a.AgentID, a.Title))
				} else {
					Event(j, child.ID, "squad.dispatched", a.AgentID+"："+a.Title)
				}
			}
			j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "复核阶段结果并决定后续流程", AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "waiting_members", Dependencies: deps})
			j.Issues[0].Phase = "waiting_members"
		case "complete":
			j.Issues[0].Status = "done"
			j.Issues[0].Phase = "delivered"
			j.Issues[0].Result = &f
			Event(j, j.Issues[0].ID, "squad.delivered", f.Summary)
		case "blocked":
			j.Issues[0].Status = "blocked"
			j.Issues[0].Phase = "human_input_required"
			j.Issues[0].Error = f.Summary
			Event(j, id, "squad.blocked", "队长判定任务受阻，等待人工介入: "+f.Summary)
		}
	} else if f.WorkflowAction == "blocked" {
		i.Status = "failed"
		i.Phase = "member_blocked"
		i.Error = f.Summary
		Event(j, id, "squad.member_blocked", "队员执行受阻: "+f.Summary)
	}
	squadMessage(j, id, j.Issues[0].ID, id, Issue(j, id).AgentID, "", "result", f.Summary+"\n"+f.Report, now)
	Event(j, id, "run.completed", f.Summary)
	return nil
}

func ResumeSquad(j *model.DiagnosisJob, guidance string, now time.Time, authors ...string) error {
	if j.Kind != "squad" || (j.Issues[0].Status != "blocked" && j.Issues[0].Status != "failed") || len(guidance) > 16000 {
		return errors.New("仅可用有效补充说明恢复等待人工处理或失败的小队任务")
	}
	guidance = strings.TrimSpace(guidance)
	if guidance == "" {
		guidance = "用户请求继续执行小队任务"
	}
	rounds := 0
	for _, i := range j.Issues {
		if i.Kind == "squad_leader" {
			rounds++
		}
	}
	if len(j.Issues) >= maxSquadIssues || rounds >= maxSquadRounds {
		return errors.New("小队流程已达轮次或节点上限，请新建任务")
	}
	if !j.CreatedAt.IsZero() && now.Sub(j.CreatedAt) >= j.Config.GetJobTimeout() {
		j.CreatedAt = now
	}
	j.Issues[0].Status = "in_progress"
	j.Issues[0].Phase = "resumed"
	j.Issues[0].Error = ""
	author := "admin"
	if len(authors) > 0 && authors[0] != "" {
		author = authors[0]
	}
	j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{ID: ID("guidance-"), Author: author, Content: guidance, CreatedAt: now})
	squadMessage(j, j.Issues[0].ID, j.Issues[0].ID, j.Issues[0].ID, "", author, "comment", "恢复任务："+guidance, now)
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "根据人工补充继续处理", Question: guidance, AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now})
	Event(j, j.Issues[0].ID, "squad.resumed", guidance)
	return nil
}

// RetrySquadStage resets a failed or blocked stage (and dependent stages) to runnable state.
func RetrySquadStage(j *model.DiagnosisJob, stageID string, now time.Time) error {
	if j.Kind != "squad" {
		return errors.New("仅小队任务支持阶段重试")
	}
	target := Issue(j, stageID)
	if target == nil {
		return errors.New("指定阶段未找到")
	}
	if target.Kind == "root" {
		return RetrySquadJob(j, "", now)
	}
	if target.Status != "failed" && target.Status != "blocked" && target.Status != "cancelled" {
		return errors.New("当前阶段未处于失败或阻塞状态，无需重试")
	}

	target.Status = "todo"
	target.Phase = "retry_queued"
	target.Error = ""
	target.Attempts = 0
	target.QueuedAt = now

	// Downstream dependency cascade unblocking
	for n := range j.Issues {
		k := &j.Issues[n]
		if containsString(k.Dependencies, target.ID) {
			if k.Kind == "squad_member" && (k.Phase == "dependency_failed" || k.Status == "cancelled") {
				k.Status = "todo"
				k.Phase = "queued"
				k.Error = ""
				k.QueuedAt = time.Time{}
			} else if k.Kind == "squad_leader" {
				if k.Status == "failed" || k.Status == "blocked" {
					k.Status = "todo"
					k.Phase = "waiting_members"
					k.Error = ""
					k.QueuedAt = time.Time{}
				} else if k.Phase == "waiting_members" || k.Status == "todo" {
					k.QueuedAt = time.Time{}
				}
			}
		}
	}

	// Unblock parent job if it was blocked or failed
	if j.Issues[0].Status == "blocked" || j.Issues[0].Status == "failed" {
		j.Issues[0].Status = "in_progress"
		j.Issues[0].Phase = "squad_workflow"
		j.Issues[0].Error = ""
	}
	if !j.CreatedAt.IsZero() && now.Sub(j.CreatedAt) >= j.Config.GetJobTimeout() {
		j.CreatedAt = now
	}

	Event(j, target.ID, "squad.stage_retried", "用户请求重试阶段: "+target.Title)
	Event(j, j.Issues[0].ID, "squad.resumed", "小队阶段已重新入队执行: "+target.Title)
	return nil
}

// RetrySquadJob retries a failed or blocked squad job by waking up failed stages or appending a continuation leader turn.
func RetrySquadJob(j *model.DiagnosisJob, guidance string, now time.Time, authors ...string) error {
	if j.Kind != "squad" {
		return errors.New("仅小队任务支持任务重试")
	}
	if j.Issues[0].Status != "failed" && j.Issues[0].Status != "blocked" {
		return errors.New("仅失败或等待人工处理的小队任务支持重试")
	}

	guidance = strings.TrimSpace(guidance)
	author := "admin"
	if len(authors) > 0 && authors[0] != "" {
		author = authors[0]
	}

	if !j.CreatedAt.IsZero() && now.Sub(j.CreatedAt) >= j.Config.GetJobTimeout() {
		j.CreatedAt = now
	}
	j.Issues[0].Status = "in_progress"
	j.Issues[0].Phase = "squad_workflow"
	j.Issues[0].Error = ""

	if guidance != "" {
		j.HumanGuidance = append(j.HumanGuidance, model.DiagnosisHumanGuidance{ID: ID("guidance-"), Author: author, Content: guidance, CreatedAt: now})
		squadMessage(j, j.Issues[0].ID, j.Issues[0].ID, j.Issues[0].ID, "", author, "comment", "重试任务："+guidance, now)
	}

	// 1. Check if the last squad_leader issue failed with an execution error; if so, directly retry it.
	var lastLeader *model.DiagnosisIssue
	for n := len(j.Issues) - 1; n >= 0; n-- {
		if j.Issues[n].Kind == "squad_leader" {
			lastLeader = &j.Issues[n]
			break
		}
	}
	if lastLeader != nil && (lastLeader.Status == "failed" || lastLeader.Status == "blocked") {
		lastLeader.Status = "todo"
		lastLeader.Phase = "retry_queued"
		lastLeader.Error = ""
		lastLeader.Attempts = 0
		lastLeader.QueuedAt = now
		Event(j, lastLeader.ID, "squad.stage_retried", "重新执行队长阶段: "+lastLeader.Title)
		Event(j, j.Issues[0].ID, "squad.retried", "用户请求重试小队任务")
		return nil
	}

	// 2. Check if any squad_member issue failed; if so, unblock all failed members and their dependents.
	hasFailedMember := false
	for n := range j.Issues {
		k := &j.Issues[n]
		if k.Kind == "squad_member" && (k.Status == "failed" || k.Status == "blocked") {
			k.Status = "todo"
			k.Phase = "retry_queued"
			k.Error = ""
			k.Attempts = 0
			k.QueuedAt = now
			hasFailedMember = true
			Event(j, k.ID, "squad.stage_retried", "重新执行队员阶段: "+k.Title)
		}
	}
	if hasFailedMember {
		// Also restore any dependency_failed member or waiting leader
		for n := range j.Issues {
			k := &j.Issues[n]
			if k.Kind == "squad_member" && k.Phase == "dependency_failed" {
				k.Status = "todo"
				k.Phase = "queued"
				k.Error = ""
				k.QueuedAt = time.Time{}
			} else if k.Kind == "squad_leader" && (k.Phase == "waiting_members" || k.Status == "todo") {
				k.QueuedAt = time.Time{}
			}
		}
		Event(j, j.Issues[0].ID, "squad.retried", "用户请求重试小队任务中未完成的成员阶段")
		return nil
	}

	// 3. Otherwise, append a new continuation leader turn.
	rounds := 0
	for _, i := range j.Issues {
		if i.Kind == "squad_leader" {
			rounds++
		}
	}
	if len(j.Issues) >= maxSquadIssues || rounds >= maxSquadRounds {
		return errors.New("小队流程已达轮次或节点上限，请新建任务")
	}
	continuationMsg := guidance
	if continuationMsg == "" {
		continuationMsg = "用户请求继续执行小队任务"
	}
	j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), ParentID: j.Issues[0].ID, Kind: "squad_leader", Title: "根据人工补充继续处理", Question: continuationMsg, AgentID: j.Squad.LeaderAgentID, Status: "todo", Phase: "queued", QueuedAt: now})
	Event(j, j.Issues[0].ID, "squad.retried", "用户请求重试小队任务，已追加队长协调阶段")
	return nil
}

func MaintainSquadQueues(j *model.DiagnosisJob, now time.Time, unavailable func(model.DiagnosisAgent) string) bool {
	if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
		return false
	}
	if now.Sub(j.CreatedAt) >= j.Config.GetJobTimeout() {
		_ = Cancel(j)
		j.Issues[0].Status = "failed"
		j.Issues[0].Error = "小队任务超过总时限"
		Event(j, j.Issues[0].ID, "squad.timeout", j.Issues[0].Error)
		return true
	}
	changed := false
	for n := range j.Issues {
		i := &j.Issues[n]
		if i.Kind == "root" || squadTerminal(i.Status) || i.Status == "in_progress" {
			continue
		}
		if i.Kind == "squad_member" && i.Status == "todo" {
			for _, id := range i.Dependencies {
				dep := Issue(j, id)
				if dep != nil && (dep.Status == "failed" || dep.Status == "cancelled") {
					i.Status = "failed"
					i.Phase = "dependency_failed"
					i.Error = "前置任务失败，交由队长决定后续流程"
					Event(j, i.ID, "squad.cascade_failed", fmt.Sprintf("前置依赖 %s 失败，阶段自动中止并交由队长决策", dep.ID))
					changed = true
					break
				}
			}
		}
		if i.Status == "todo" && squadReady(j, i) {
			if i.QueuedAt.IsZero() {
				i.QueuedAt = now
				changed = true
			} else if !isAgentBusyInJob(j, i, now) && now.Sub(i.QueuedAt) >= QueueTimeout(j.Config) {
				i.Status = "blocked"
				i.Error = "等待执行环境超时：" + unavailable(Agent(j, i.AgentID))
				changed = true
			}
		}
		if i.Status == "blocked" {
			if i.Kind == "squad_leader" {
				j.Issues[0].Status = "blocked"
				j.Issues[0].Phase = "human_input_required"
				j.Issues[0].Error = i.Error
				i.Status = "failed"
				i.Phase = "execution_failed"
			} else {
				i.Status = "failed"
				i.Phase = "execution_failed"
			}
			Event(j, i.ID, "squad.execution_blocked", i.Error)
			changed = true
		}
	}
	return changed
}
