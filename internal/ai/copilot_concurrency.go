package ai

import (
	"context"
	"dist-log-analyzer/internal/model"
	"sync"
)

func cloneCopilotTurns(turns []CopilotTurn) []CopilotTurn {
	if turns == nil {
		return nil
	}
	copyTurns := append([]CopilotTurn{}, turns...)
	for n := range copyTurns {
		copyTurns[n].ReActTraces = append([]string(nil), turns[n].ReActTraces...)
	}
	return copyTurns
}
func cloneCopilotState(state *model.TroubleshootingStateMachine) *model.TroubleshootingStateMachine {
	if state == nil {
		return nil
	}
	result := *state
	result.ConfirmedFacts = append([]model.CausalAnchor(nil), state.ConfirmedFacts...)
	result.RuledOutCauses = append([]model.CausalAnchor(nil), state.RuledOutCauses...)
	result.ActiveHypotheses = append([]model.CausalAnchor(nil), state.ActiveHypotheses...)
	result.PendingActions = append([]string(nil), state.PendingActions...)
	return &result
}
func cloneCopilotSession(session *CopilotSession) *CopilotSession {
	if session == nil {
		return nil
	}
	result := *session
	result.Messages = append([]model.AICopilotMessage(nil), session.Messages...)
	result.Turns = cloneCopilotTurns(session.Turns)
	result.StateMachine = cloneCopilotState(session.StateMachine)
	return &result
}

// Tickets bind delayed writes to the exact conversation generation and turn.
// Clearing, eviction/reloading, or a newer turn invalidates previous tickets.
type copilotSessionTicket struct {
	key      string
	session  *CopilotSession
	revision uint64
}

func (cm *CopilotManager) captureSession(username, archiveID, filePath string) (copilotSessionTicket, *CopilotSession) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	session := cm.getOrCreateFileSessionLocked(username, archiveID, filePath)
	return copilotSessionTicket{session.Key, session, session.memoryRevision}, cloneCopilotSession(session)
}
func (cm *CopilotManager) ticketCurrentLocked(ticket copilotSessionTicket) bool {
	session := cm.sessions[ticket.key]
	return ticket.session != nil && session == ticket.session && session.memoryRevision == ticket.revision
}
func (cm *CopilotManager) setSummaryIfCurrent(ticket copilotSessionTicket, username, archiveID, filePath, summary string) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if !cm.ticketCurrentLocked(ticket) {
		return false
	}
	cm.setRollingSummaryLocked(username, archiveID, filePath, summary)
	return true
}
func (cm *CopilotManager) setStateIfCurrent(ticket copilotSessionTicket, username, archiveID, filePath string, state *model.TroubleshootingStateMachine) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if !cm.ticketCurrentLocked(ticket) {
		return false
	}
	cm.setStateMachineLocked(username, archiveID, filePath, state)
	return true
}
func (cm *CopilotManager) appendTurnIfCurrent(ticket copilotSessionTicket, username, archiveID, filePath string, turn CopilotTurn) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if !cm.ticketCurrentLocked(ticket) {
		return false
	}
	cm.appendTurnLocked(username, archiveID, filePath, turn)
	return true
}

// Only turns in the same user's conversation wait for one another. Other users,
// archives and files never hold a global model/network lock.
type copilotRequestGate struct {
	slot  chan struct{}
	users int
}

func (cm *CopilotManager) acquireConversation(ctx context.Context, username, archiveID, filePath string) (func(), error) {
	key := cm.SessionKey(username, archiveID, filePath)
	cm.requestMu.Lock()
	if cm.requests == nil {
		cm.requests = map[string]*copilotRequestGate{}
	}
	gate := cm.requests[key]
	if gate == nil {
		gate = &copilotRequestGate{slot: make(chan struct{}, 1)}
		cm.requests[key] = gate
	}
	gate.users++
	cm.requestMu.Unlock()
	drop := func() {
		cm.requestMu.Lock()
		defer cm.requestMu.Unlock()
		gate.users--
		if gate.users == 0 {
			delete(cm.requests, key)
		}
	}
	select {
	case gate.slot <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-gate.slot
			drop()
			return nil, err
		}
		var once sync.Once
		return func() { once.Do(func() { <-gate.slot; drop() }) }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}
