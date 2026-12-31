package react

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
)

var (
	// ErrWorkSlice indicates the execution loop exhausted its assigned step budget without concluding.
	ErrWorkSlice = errors.New("work slice budget exhausted without finding")
	// ErrContextExceeded indicates the context byte budget exceeded safe operational limits.
	ErrContextExceeded = errors.New("context byte budget exceeded safe operational limits")
)

type reactTurn struct {
	toolReqText string
	toolResText string
}

// Engine orchestrates multi-step ReAct reasoning, tool execution, and self-healing.
type Engine struct{}

// NewEngine creates a new ReAct execution engine.
func NewEngine() *Engine {
	return &Engine{}
}

// Run executes the unified ReAct loop.
func (e *Engine) Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	start := time.Now()
	policy := req.Policy.Effective()

	if req.Codec == nil {
		req.Codec = &JSONEnvelopeCodec{}
	}
	if req.EventSink == nil {
		req.EventSink = NopEventSink{}
	}

	system := req.SystemPrompt
	prompt := req.InitialPrompt
	if prompt == "" {
		prompt = req.BasePrompt
	}
	basePrompt := req.BasePrompt
	if basePrompt == "" {
		basePrompt = prompt
	}

	recoveryMemory := req.InitialMemory
	recoveries := req.InitialRecoveries
	compactions := req.InitialCompactions
	recoveryPending := req.PriorStateResume

	if recoveryPending && req.CheckpointHooks.OnResume != nil {
		if err := req.CheckpointHooks.OnResume(recoveryMemory); err != nil {
			return nil, err
		}
	}

	guard := NewLoopGuard(policy.LoopGuardMaxDuplicates, policy.LoopGuardMaxZeroHits, req.IsSearchTool)
	ledger := NewEvidenceLedger()
	if recoveryMemory != "" {
		ledger.Record(recoveryMemory)
	}

	router := NewToolRouter(
		guard,
		req.ToolExecutor,
		policy.MaxParallelTools,
		req.AvailableTools,
		req.ToolHelpProvider,
		ledger,
		req.EventSink,
		req.IsReadOnlyTool,
	)

	sliceLimit := req.SliceLimit
	if sliceLimit <= 0 {
		sliceLimit = 12
	}

	var latestTool string
	var turns []reactTurn
	var traces []string
	invalidResponses := 0
	inLoopValidationRetries := 0
	contextBytes := len(prompt) + len(system)

	for step := 0; step < sliceLimit; step++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if contextBytes > 1500000 {
			return nil, ErrContextExceeded
		}

		req.EventSink.OnStepStart(step)

		if req.GeneratePrompt != nil {
			prompt = req.GeneratePrompt(basePrompt, traces, step+1)
			contextBytes = len(prompt) + len(system)
		}

		// Context Compaction Watermark Check
		if !req.Incremental && latestTool != "" && compactions < 4 && req.CompactPrompt != nil {
			if budget, ok := aicontext.Plan(ctx, system, prompt); ok && budget.Window > 0 && budget.Total() > budget.Window*policy.CompactionWatermarkPct/100 {
				compact := req.CompactPrompt(basePrompt, latestTool)
				if len(compact) < len(prompt) {
					if req.CheckpointHooks.OnCompaction != nil {
						if err := req.CheckpointHooks.OnCompaction(recoveryMemory); err != nil {
							return nil, err
						}
					}
					prompt = compact
					contextBytes = len(prompt) + len(system)
					compactions++
					recoveryPending = true
				}
			}
		}

		if recoveryPending && req.CheckpointHooks.OnPhase != nil {
			if e := req.CheckpointHooks.OnPhase("context_resuming"); e != nil {
				return nil, e
			}
		}

		answer, err := req.ModelInvoker(ctx, system, prompt)
		if recoveryPending {
			phase := "context_recovered"
			if err != nil {
				phase = "context_recovery_failed"
			}
			if req.CheckpointHooks.OnPhase != nil {
				if e := req.CheckpointHooks.OnPhase(phase); e != nil {
					return nil, e
				}
			}
			aicontext.RecordRecovery(err == nil)
			recoveryPending = false
		}

		if err != nil {
			if !req.Incremental && aicontext.IsExceeded(err) && recoveries < 2 && latestTool != "" && req.RecoverPrompt != nil {
				recovered := req.RecoverPrompt(basePrompt, latestTool)
				if len(recovered) < len(prompt) {
					if req.CheckpointHooks.OnRecovery != nil {
						if saveErr := req.CheckpointHooks.OnRecovery(recoveryMemory); saveErr != nil {
							return nil, saveErr
						}
					}
					prompt = recovered
					contextBytes = len(prompt) + len(system)
					recoveries++
					recoveryPending = true
					continue
				}
			}
			return nil, err
		}

		if len(answer) > 1280000 {
			return nil, errors.New("model response exceeds byte limit")
		}

		parsedStep, decErr := req.Codec.Decode(answer)
		if decErr != nil {
			invalidResponses++
			if invalidResponses >= 3 {
				if strings.Contains(decErr.Error(), "unknown field") {
					return nil, fmt.Errorf("protocol schema mismatch (unknown field; check Manager/client version compatibility): %w", decErr)
				}
				return nil, fmt.Errorf("model returned invalid protocol structure: %w", decErr)
			}
			correction := req.Codec.FormatInvalidCorrection(decErr, "")
			if req.Incremental {
				prompt = "Previous response was not valid or was truncated. Please correct and return valid format:\n" + correction
				contextBytes += len(prompt)
			} else {
				prompt += "\n" + correction
				contextBytes = len(prompt) + len(system)
			}
			continue
		}

		if parsedStep.Thought != "" {
			req.EventSink.OnThought(parsedStep.Thought)
		}

		// Handle Final Deliverable
		if parsedStep.IsFinal {
			if req.IncompleteChecker != nil {
				if reason := req.IncompleteChecker(parsedStep); reason != "" {
					invalidResponses++
					if invalidResponses >= 3 {
						return &RunResult{
							FinalStep:      parsedStep,
							FinalFinding:   parsedStep.ResultFinding,
							FinalText:      parsedStep.FinalText,
							StepsCompleted: step + 1,
							Traces:         traces,
							EvidenceLedger: ledger.List(),
							Duration:       time.Since(start),
						}, nil
					}
					correction := req.Codec.FormatIncompleteCorrection(reason, false)
					if req.Incremental {
						prompt = "Previous response was incomplete or truncated. Please correct and return valid format:\n" + correction
						contextBytes += len(prompt)
					} else {
						prompt += "\n" + correction
						contextBytes = len(prompt) + len(system)
					}
					continue
				}
			}

			if req.BogusMissingChecker != nil && req.BogusMissingChecker(parsedStep) {
				invalidResponses++
				if invalidResponses >= 3 {
					return &RunResult{
						FinalStep:      parsedStep,
						FinalFinding:   parsedStep.ResultFinding,
						FinalText:      parsedStep.FinalText,
						StepsCompleted: step + 1,
						Traces:         traces,
						EvidenceLedger: ledger.List(),
						Duration:       time.Since(start),
					}, nil
				}
				correction := "【诊断提醒与协议纠正 / PROTOCOL CORRECTION】\n" +
					"警告：检测到你误以为平台工具必须在本地作为可执行命令或 MCP 存在（如调用 ToolSearch/ExecuteTool 失败）并得出了“平台工具不可用/未能登记证据”的错误结论！\n" +
					"1. 宿主本地能力：你可自由使用 Shell、Python 脚本、rg/grep 分析 ../inputs/ 或沙箱 /inputs/ 目录下的日志；\n" +
					"2. 平台工具协议：诊断与登记工具由平台服务端执行。若需检索远端日志或登记已发现的异常行号以获取 ev-... 证据 ID，直接在回复中输出纯 JSON 工具信封，例如：\n" +
					"   {\"tool\":{\"name\":\"register_remote_evidence\",\"file\":\"<授权日志相对路径>\",\"start_line\":10,\"end_line\":12,\"excerpt\":\"...\",\"statement\":\"...\"},\"memory\":\"零下载直登异常行\"}\n" +
					"   或\n" +
					"   {\"tool\":{\"name\":\"register_local_evidence\",\"materialization_id\":\"...\",\"start_line\":10,\"end_line\":12},\"memory\":\"登记已物化异常行\"}\n" +
					"   或\n" +
					"   {\"tool\":{\"name\":\"read_log_context\",\"file\":\"...\",\"start_line\":1},\"memory\":\"读取原文上下文\"}\n" +
					"平台服务端收到后会在下一轮返回权威数据。请立即通过本地脚本分析或输出标准 {\"tool\":...} 信封开展调查！"
				if req.Incremental {
					prompt = correction
					contextBytes += len(prompt)
				} else {
					prompt += "\n" + correction
					contextBytes = len(prompt) + len(system)
				}
				continue
			}

			// In-Loop Validation & Self-Healing
			if req.DeliverableValidator != nil && inLoopValidationRetries < policy.InLoopValidationRetries {
				if valErr := req.DeliverableValidator(parsedStep); valErr != nil {
					inLoopValidationRetries++
					correction := fmt.Sprintf("【交付结果校验未通过，请原地修正 / IN-LOOP VALIDATION FAILED】\n驳回原因: %s\n请根据上述具体问题，在当前上下文中直接纠正并重新输出合法的 result JSON（无需重新执行工具）。", valErr.Error())
					if req.Incremental {
						prompt = "Previous result validation failed:\n" + correction
						contextBytes += len(prompt)
					} else {
						prompt += "\n" + correction
						contextBytes = len(prompt) + len(system)
					}
					continue
				}
			}

			return &RunResult{
				FinalStep:      parsedStep,
				FinalFinding:   parsedStep.ResultFinding,
				FinalText:      parsedStep.FinalText,
				StepsCompleted: step + 1,
				Traces:         traces,
				EvidenceLedger: ledger.List(),
				Duration:       time.Since(start),
			}, nil
		}

		// Hard Step Budget Limit Guard
		remainingSteps := sliceLimit - step
		if remainingSteps <= 1 {
			invalidResponses++
			if invalidResponses >= 3 {
				fallbackFinding := &model.DiagnosisFinding{
					Summary:  "达到执行片段最大步数预算限制，自动收敛",
					Verdict:  "insufficient",
					Memory:   recoveryMemory,
					Unknowns: []string{"达到最大步数预算限制，未能在预算内完成所有排查"},
				}
				return &RunResult{
					FinalStep: &ParsedStep{
						ResultFinding: fallbackFinding,
						IsFinal:       true,
						Memory:        recoveryMemory,
					},
					FinalFinding:   fallbackFinding,
					FinalText:      "达到执行片段最大步数预算限制，自动收敛",
					StepsCompleted: step + 1,
					Traces:         traces,
					EvidenceLedger: ledger.List(),
					HaltedByBudget: true,
					Duration:       time.Since(start),
				}, nil
			}
			correction := req.Codec.FormatBudgetLimitWarning()
			step--
			if req.Incremental {
				prompt = "Execution limit reached:\n" + correction
				contextBytes += len(prompt)
			} else {
				prompt += "\n" + correction
				contextBytes = len(prompt) + len(system)
			}
			continue
		}

		if parsedStep.Memory != "" {
			recoveryMemory = parsedStep.Memory
			ledger.Record(recoveryMemory)
		}

		// Tool Execution
		outcomes, execErr := router.ExecuteBatch(ctx, parsedStep.ToolCalls)
		if aicontext.IsPersistence(execErr) {
			return nil, execErr
		}

		var batchCallLog strings.Builder
		var batchResLog strings.Builder
		for _, out := range outcomes {
			if aicontext.IsPersistence(out.Err) {
				return nil, out.Err
			}
			batchCallLog.WriteString(out.ToolCallLog)
			batchResLog.WriteString(out.ToolResLog)
			if parsedStep.Thought != "" {
				traces = append(traces, fmt.Sprintf("Thought: %s\nAction: %s\nAction Input: %s\nObservation: %s", parsedStep.Thought, out.Name, out.InputRaw, out.OutputText))
			} else {
				traces = append(traces, fmt.Sprintf("Action: %s\nAction Input: %s\nObservation: %s", out.Name, out.InputRaw, out.OutputText))
			}
		}

		if len(outcomes) > 0 {
			firstToolName := outcomes[0].Name
			if len(outcomes) > 1 {
				firstToolName = fmt.Sprintf("%s(等%d个并发工具)", firstToolName, len(outcomes))
			}
			if req.CheckpointHooks.OnToolStart != nil {
				if saveErr := req.CheckpointHooks.OnToolStart(parsedStep.Memory, firstToolName, batchCallLog.String()); saveErr != nil {
					return nil, saveErr
				}
			}
			if req.CheckpointHooks.OnToolEnd != nil {
				if saveErr := req.CheckpointHooks.OnToolEnd(recoveryMemory, firstToolName, batchResLog.String()); saveErr != nil {
					return nil, fmt.Errorf("persist tool outcome: %w", saveErr)
				}
			}
		}

		// Soft Deadline Warning
		stepResStr := batchResLog.String()
		if remainingSteps-1 <= policy.SoftDeadlineWarnSteps {
			stepResStr += req.Codec.FormatSoftDeadlineWarning(remainingSteps - 1)
			req.EventSink.OnWarning(fmt.Sprintf("Soft deadline warning: %d steps remaining", remainingSteps-1))
		}

		rawReq := parsedStep.Raw
		if rawReq == "" {
			rawReq = answer
		}
		latestTool = "\nAssistant tool request:\n" + rawReq + "\nTool result:\n" + stepResStr
		turns = append(turns, reactTurn{toolReqText: rawReq, toolResText: stepResStr})

		currentLedger := ledger.List()
		if req.Incremental {
			prompt = "Tool result:\n" + stepResStr
			if len(currentLedger) > 0 {
				prompt += "\n## [常驻证据账本 / PERSISTENT EVIDENCE LEDGER]: " + strings.Join(currentLedger, ", ") + "\n"
			}
			contextBytes += len(rawReq) + len(prompt)
		} else {
			var fullHistory strings.Builder
			fullHistory.WriteString(basePrompt)
			for turnIdx, tItem := range turns {
				resBody := tItem.toolResText
				if len(turns)-turnIdx > policy.ObsMaskHotTurns && len(resBody) > policy.ObsMaskThresholdBytes {
					resBody = MaskObservation(resBody, policy.ObsMaskThresholdBytes)
				}
				fullHistory.WriteString("\nAssistant tool request:\n")
				fullHistory.WriteString(tItem.toolReqText)
				fullHistory.WriteString("\nTool result:\n")
				fullHistory.WriteString(resBody)
			}
			if len(currentLedger) > 0 {
				fullHistory.WriteString("\n\n## [已确认有效证据账本 / VERIFIED EVIDENCE LEDGER (DO NOT LOSE)]\n- 跨轮常驻已登记物理证据: ")
				fullHistory.WriteString(strings.Join(currentLedger, ", "))
				fullHistory.WriteString("\n")
			}
			prompt = fullHistory.String()
			contextBytes = len(prompt) + len(system)
		}

		if contextBytes > 1500000 {
			return nil, ErrContextExceeded
		}
	}

	return nil, ErrWorkSlice
}
