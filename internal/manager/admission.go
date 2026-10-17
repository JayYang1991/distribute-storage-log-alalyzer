package manager

import (
	"context"
	"errors"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

var (
	// ErrQueueFull 排队等待队列已满
	ErrQueueFull = errors.New("推演等待队列已满")
	// ErrQueueTimeout 排队等待超时
	ErrQueueTimeout = errors.New("排队等待超时")
	// ErrInputTooLarge 输入日志过大
	ErrInputTooLarge = errors.New("日志文件大小超过单次推演上限")
	// ErrTempExhausted 临时存储配额耗尽
	ErrTempExhausted = errors.New("Manager 本地临时存储配额已耗尽")
)

// AdmissionLease 准入租约 (严格保证 exactly-once 释放)
type AdmissionLease struct {
	controller  *SingleFileAdmissionController
	username    string
	releaseOnce sync.Once
}

// Release 释放已占用的全局与单用户推演槽位 (幂等且仅释放一次)
func (l *AdmissionLease) Release() {
	if l == nil {
		return
	}
	l.releaseOnce.Do(func() {
		if l.controller != nil {
			l.controller.releaseLease(l)
		}
	})
}

type admissionWaiter struct {
	id       uint64
	username string
	granted  *AdmissionLease
	done     chan struct{}
}

// SingleFileAdmissionController 单文件 AI 推演容量准入控制器 (Phase 3a)
// 管理全局最大并发槽位、单用户槽位、FIFO 等待队列与临时存储配额
type SingleFileAdmissionController struct {
	limits           model.SingleFileAILimits
	mu               sync.Mutex
	activeGlobal     int
	activePerUser    map[string]int
	waiters          []*admissionWaiter
	currentTempBytes int64
	nextWaiterID     uint64
}

// NewSingleFileAdmissionController 实例化准入控制器
func NewSingleFileAdmissionController(limits model.SingleFileAILimits) *SingleFileAdmissionController {
	norm := limits.Normalize()
	return &SingleFileAdmissionController{
		limits:        norm,
		activePerUser: make(map[string]int),
		waiters:       make([]*admissionWaiter, 0),
	}
}

// Limits 返回当前归一化后的配额上限
func (c *SingleFileAdmissionController) Limits() model.SingleFileAILimits {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.limits
}

// ActiveStats 返回当前活跃槽位与排队数量
func (c *SingleFileAdmissionController) ActiveStats() (global int, queued int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeGlobal, len(c.waiters)
}

// UserActiveCount 返回指定用户的活跃槽位数
func (c *SingleFileAdmissionController) UserActiveCount(username string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activePerUser[username]
}

// Acquire 申请单文件 AI 推演槽位 (严格保证原子握手与取消/超时无泄漏)
func (c *SingleFileAdmissionController) Acquire(ctx context.Context, username string) (*AdmissionLease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()

	// 1. 若当前有可用全局槽位与用户槽位，直接发放租约
	if c.activeGlobal < c.limits.MaxActiveGlobal && c.activePerUser[username] < c.limits.MaxActivePerUser {
		c.activeGlobal++
		c.activePerUser[username]++
		lease := &AdmissionLease{
			controller: c,
			username:   username,
		}
		c.mu.Unlock()
		return lease, nil
	}

	// 2. 检查排队队列是否已满
	if len(c.waiters) >= c.limits.MaxPendingQueue {
		c.mu.Unlock()
		return nil, ErrQueueFull
	}

	// 3. 入队等待
	c.nextWaiterID++
	waiter := &admissionWaiter{
		id:       c.nextWaiterID,
		username: username,
		done:     make(chan struct{}),
	}
	c.waiters = append(c.waiters, waiter)
	c.mu.Unlock()

	queueTimeout := time.Duration(c.limits.QueueWaitTimeoutSec) * time.Second
	timer := time.NewTimer(queueTimeout)
	defer timer.Stop()

	select {
	case <-waiter.done:
		// 成功被唤醒并获取租约
		return waiter.granted, nil

	case <-ctx.Done():
		c.mu.Lock()
		if waiter.granted != nil {
			// 竞态保护: 在 ctx.Done() 触发的瞬间已经被 scheduleEligibleLocked 赋予了租约
			// 必须在锁内原子归还租约，确保槽位与计数器绝对不泄露！
			c.releaseLeaseLocked(waiter.granted)
			c.mu.Unlock()
			return nil, ctx.Err()
		}
		// 尚未获得租约，从等待队列中安全移除
		c.removeWaiterLocked(waiter.id)
		c.mu.Unlock()
		return nil, ctx.Err()

	case <-timer.C:
		c.mu.Lock()
		if waiter.granted != nil {
			// 竞态保护: 在 timer 超时的瞬间已被赋予租约，原子释放归还
			c.releaseLeaseLocked(waiter.granted)
			c.mu.Unlock()
			return nil, ErrQueueTimeout
		}
		c.removeWaiterLocked(waiter.id)
		c.mu.Unlock()
		return nil, ErrQueueTimeout
	}
}

func (c *SingleFileAdmissionController) removeWaiterLocked(id uint64) {
	for i, w := range c.waiters {
		if w.id == id {
			c.waiters = append(c.waiters[:i], c.waiters[i+1:]...)
			break
		}
	}
}

func (c *SingleFileAdmissionController) releaseLease(l *AdmissionLease) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseLeaseLocked(l)
}

func (c *SingleFileAdmissionController) releaseLeaseLocked(l *AdmissionLease) {
	if l == nil {
		return
	}
	c.activeGlobal--
	if c.activeGlobal < 0 {
		c.activeGlobal = 0
	}
	c.activePerUser[l.username]--
	if c.activePerUser[l.username] <= 0 {
		delete(c.activePerUser, l.username)
	}

	// 调度所有后续满足条件的排队者
	c.scheduleEligibleLocked()
}

func (c *SingleFileAdmissionController) scheduleEligibleLocked() {
	for c.activeGlobal < c.limits.MaxActiveGlobal {
		selectedIdx := -1
		for i, w := range c.waiters {
			if c.activePerUser[w.username] < c.limits.MaxActivePerUser {
				selectedIdx = i
				break
			}
		}
		if selectedIdx < 0 {
			break
		}
		w := c.waiters[selectedIdx]
		c.waiters = append(c.waiters[:selectedIdx], c.waiters[selectedIdx+1:]...)
		c.activeGlobal++
		c.activePerUser[w.username]++
		w.granted = &AdmissionLease{
			controller: c,
			username:   w.username,
		}
		close(w.done)
	}
}

// TempBytesTracker 动态监控与跟踪临时文件写入大小 (支持未知大小流式传输与分块写入)
type TempBytesTracker struct {
	controller *SingleFileAdmissionController
	maxAllowed int64
	allocated  int64
	mu         sync.Mutex
	released   bool
}

// NewTempTracker 创建临时存储用量跟踪器
func (c *SingleFileAdmissionController) NewTempTracker(maxAllowed int64) *TempBytesTracker {
	if maxAllowed <= 0 {
		maxAllowed = c.limits.MaxTempBytes
	}
	return &TempBytesTracker{
		controller: c,
		maxAllowed: maxAllowed,
	}
}

// AcquireTempTracker 兼容旧调用别名
func (c *SingleFileAdmissionController) AcquireTempTracker() *TempBytesTracker {
	return c.NewTempTracker(0)
}

// AddBytes 尝试为当前下载追加分配临时存储字节
func (t *TempBytesTracker) AddBytes(n int64) error {
	if n <= 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released {
		return errors.New("临时存储跟踪器已释放")
	}

	t.controller.mu.Lock()
	defer t.controller.mu.Unlock()

	if t.controller.currentTempBytes+n > t.maxAllowed {
		return ErrTempExhausted
	}

	t.controller.currentTempBytes += n
	t.allocated += n
	return nil
}

// Release 释放当前跟踪器已占用的临时存储字节 (幂等)
func (t *TempBytesTracker) Release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.released {
		return
	}
	t.released = true

	t.controller.mu.Lock()
	defer t.controller.mu.Unlock()

	t.controller.currentTempBytes -= t.allocated
	if t.controller.currentTempBytes < 0 {
		t.controller.currentTempBytes = 0
	}
	t.allocated = 0
}

// CurrentAllocated 返回当前跟踪器所分配的字节
func (t *TempBytesTracker) CurrentAllocated() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.allocated
}
