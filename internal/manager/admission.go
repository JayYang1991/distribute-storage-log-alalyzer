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
	id        uint64
	username  string
	createdAt time.Time
	granted   *AdmissionLease
	done      chan struct{}
}

type reservationKind int

const (
	reservationImmediate reservationKind = iota
	reservationQueued
)

// AdmissionReservation 具备所有权的准入预留句柄 (Phase 3b)
// 保证在任务创建到工作协程真正启动期间槽位被严格独占，绝不发生超卖或被他人抢占
type AdmissionReservation struct {
	controller *SingleFileAdmissionController
	username   string
	kind       reservationKind
	waiter     *admissionWaiter
	createdAt  time.Time
	consumed   bool
	released   bool
	lease      *AdmissionLease
}

// IsImmediate 返回当前预留是否为无需排队的即时执行槽位
func (r *AdmissionReservation) IsImmediate() bool {
	return r.kind == reservationImmediate
}

// Username 返回该预留绑定的用户名
func (r *AdmissionReservation) Username() string {
	return r.username
}

// Wait 等待并消费自身预留槽位，转正为正式执行租约 (保证单句柄原子消费一次，超时或取消时自动回滚)
func (r *AdmissionReservation) Wait(ctx context.Context) (*AdmissionLease, error) {
	if r == nil {
		return nil, errors.New("nil reservation")
	}

	ctrl := r.controller
	if ctrl == nil {
		return nil, errors.New("nil controller in reservation")
	}

	ctrl.mu.Lock()
	if r.released {
		ctrl.mu.Unlock()
		return nil, errors.New("reservation already released")
	}
	if r.consumed {
		lease := r.lease
		ctrl.mu.Unlock()
		return lease, nil
	}

	if err := ctx.Err(); err != nil {
		r.released = true
		if r.kind == reservationImmediate {
			ctrl.reservedActive--
			if ctrl.reservedActive < 0 {
				ctrl.reservedActive = 0
			}
			ctrl.reservedActivePerUser[r.username]--
			if ctrl.reservedActivePerUser[r.username] <= 0 {
				delete(ctrl.reservedActivePerUser, r.username)
			}
			ctrl.scheduleEligibleLocked()
		} else if r.waiter != nil {
			if r.waiter.granted != nil {
				ctrl.releaseLeaseLocked(r.waiter.granted)
				r.waiter.granted = nil
			} else {
				ctrl.removeWaiterLocked(r.waiter.id)
			}
		}
		ctrl.mu.Unlock()
		return nil, err
	}

	// 1. 即时预留 (Immediate): 原子转正
	if r.kind == reservationImmediate {
		r.consumed = true
		ctrl.reservedActive--
		if ctrl.reservedActive < 0 {
			ctrl.reservedActive = 0
		}
		ctrl.reservedActivePerUser[r.username]--
		if ctrl.reservedActivePerUser[r.username] <= 0 {
			delete(ctrl.reservedActivePerUser, r.username)
		}

		ctrl.activeGlobal++
		ctrl.activePerUser[r.username]++
		lease := &AdmissionLease{
			controller: ctrl,
			username:   r.username,
		}
		r.lease = lease
		ctrl.mu.Unlock()
		return lease, nil
	}

	// 2. 排队预留 (Queued): 若调度器已提前分配
	if r.waiter != nil && r.waiter.granted != nil {
		r.consumed = true
		r.lease = r.waiter.granted
		lease := r.lease
		ctrl.mu.Unlock()
		return lease, nil
	}

	waiterDone := r.waiter.done
	timeoutSec := ctrl.limits.QueueWaitTimeoutSec
	queueTimeout := time.Duration(timeoutSec) * time.Second
	remaining := queueTimeout - time.Since(r.createdAt)
	if remaining < 0 {
		remaining = 0
	}
	ctrl.mu.Unlock()

	timer := time.NewTimer(remaining)
	defer timer.Stop()

	select {
	case <-waiterDone:
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()

		if r.released {
			return nil, errors.New("reservation already released")
		}
		if r.consumed {
			return r.lease, nil
		}
		if r.waiter.granted == nil {
			return nil, errors.New("waiter was evicted or canceled without grant")
		}

		r.consumed = true
		r.lease = r.waiter.granted
		return r.lease, nil

	case <-ctx.Done():
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()
		if r.consumed {
			return r.lease, nil
		}
		if !r.released {
			r.released = true
			if r.waiter != nil {
				if r.waiter.granted != nil {
					ctrl.releaseLeaseLocked(r.waiter.granted)
					r.waiter.granted = nil
				} else {
					ctrl.removeWaiterLocked(r.waiter.id)
				}
			}
		}
		return nil, ctx.Err()

	case <-timer.C:
		ctrl.mu.Lock()
		defer ctrl.mu.Unlock()
		if r.consumed {
			return r.lease, nil
		}
		if !r.released {
			r.released = true
			if r.waiter != nil {
				if r.waiter.granted != nil {
					ctrl.releaseLeaseLocked(r.waiter.granted)
					r.waiter.granted = nil
				} else {
					ctrl.removeWaiterLocked(r.waiter.id)
				}
			}
		}
		return nil, ErrQueueTimeout
	}
}

// Release 释放已预留但未实际消费的槽位 (幂等且安全归还计数)
func (r *AdmissionReservation) Release() {
	if r == nil {
		return
	}
	ctrl := r.controller
	if ctrl == nil {
		return
	}

	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()

	if r.consumed || r.released {
		return
	}
	r.released = true

	if r.kind == reservationImmediate {
		ctrl.reservedActive--
		if ctrl.reservedActive < 0 {
			ctrl.reservedActive = 0
		}
		ctrl.reservedActivePerUser[r.username]--
		if ctrl.reservedActivePerUser[r.username] <= 0 {
			delete(ctrl.reservedActivePerUser, r.username)
		}
		ctrl.scheduleEligibleLocked()
	} else if r.kind == reservationQueued && r.waiter != nil {
		if r.waiter.granted != nil {
			// 在调用 Release 的瞬间，后台调度器恰好已经将租约授予了该 waiter
			// 必须原子释放已授予的租约并触发下一轮调度，防止租约泄露！
			ctrl.releaseLeaseLocked(r.waiter.granted)
			r.waiter.granted = nil
		} else {
			ctrl.removeWaiterLocked(r.waiter.id)
		}
	}
}

// AdmissionMetricsRecorder 准入指标记录器接口
type AdmissionMetricsRecorder interface {
	RecordAdmissionRequest(status string)
}

// SingleFileAdmissionController 单文件 AI 推演容量准入控制器 (Phase 3a + 3b)
// 管理全局最大并发槽位、单用户槽位、FIFO 等待队列与临时存储配额
type SingleFileAdmissionController struct {
	limits                model.SingleFileAILimits
	mu                    sync.Mutex
	activeGlobal          int
	activePerUser         map[string]int
	reservedActive        int
	reservedActivePerUser map[string]int
	waiters               []*admissionWaiter
	currentTempBytes      int64
	nextWaiterID          uint64
	metrics               AdmissionMetricsRecorder
}

// NewSingleFileAdmissionController 实例化准入控制器
func NewSingleFileAdmissionController(limits model.SingleFileAILimits) *SingleFileAdmissionController {
	norm := limits.Normalize()
	return &SingleFileAdmissionController{
		limits:                norm,
		activePerUser:         make(map[string]int),
		reservedActivePerUser: make(map[string]int),
		waiters:               make([]*admissionWaiter, 0),
	}
}

// SetMetricsRecorder 配置准入指标记录器
func (c *SingleFileAdmissionController) SetMetricsRecorder(rec AdmissionMetricsRecorder) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.metrics = rec
}

// MetricsSnapshot 获取实时活跃槽位、预留槽位、排队长度与临时存储字节快照 (并发安全无额外锁争用)
func (c *SingleFileAdmissionController) MetricsSnapshot() (active int, reserved int, pending int, tempBytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeGlobal, c.reservedActive, len(c.waiters), c.currentTempBytes
}

// Reserve 在执行网络/文件探测前原子申请专属预留句柄，防止突发请求绕过 active+pending 容量上限
func (c *SingleFileAdmissionController) Reserve(username string) (*AdmissionReservation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()

	// 1. 若当前全局可用槽位 (包含已分配 + 已预留) 与单用户配额均未满，分配即时执行预留
	if c.activeGlobal+c.reservedActive < c.limits.MaxActiveGlobal &&
		c.activePerUser[username]+c.reservedActivePerUser[username] < c.limits.MaxActivePerUser {
		c.reservedActive++
		c.reservedActivePerUser[username]++
		if c.metrics != nil {
			c.metrics.RecordAdmissionRequest("accepted")
		}
		return &AdmissionReservation{
			controller: c,
			username:   username,
			kind:       reservationImmediate,
			createdAt:  now,
		}, nil
	}

	// 2. 否则需要排队，检查等待队列容量是否超限 (现有 waiters)
	if len(c.waiters) >= c.limits.MaxPendingQueue {
		if c.metrics != nil {
			c.metrics.RecordAdmissionRequest("rejected")
		}
		return nil, ErrQueueFull
	}

	// 3. 分配排队预留，创建并绑定专属 waiter
	c.nextWaiterID++
	waiter := &admissionWaiter{
		id:        c.nextWaiterID,
		username:  username,
		createdAt: now,
		done:      make(chan struct{}),
	}
	c.waiters = append(c.waiters, waiter)
	if c.metrics != nil {
		c.metrics.RecordAdmissionRequest("accepted")
	}

	return &AdmissionReservation{
		controller: c,
		username:   username,
		kind:       reservationQueued,
		waiter:     waiter,
		createdAt:  now,
	}, nil
}

// Limits 返回当前归一化后的配额上限
func (c *SingleFileAdmissionController) Limits() model.SingleFileAILimits {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.limits
}

// ActiveStats 返回当前活跃槽位 (含预留执行槽位) 与排队数量
func (c *SingleFileAdmissionController) ActiveStats() (global int, queued int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeGlobal + c.reservedActive, len(c.waiters)
}

// UserActiveCount 返回指定用户的活跃槽位数 (含已预留执行槽位)
func (c *SingleFileAdmissionController) UserActiveCount(username string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activePerUser[username] + c.reservedActivePerUser[username]
}

// Acquire 申请单文件 AI 推演槽位 (基于 Reserve 与 Wait 实现完全统一的所有权语义)
func (c *SingleFileAdmissionController) Acquire(ctx context.Context, username string) (*AdmissionLease, error) {
	res, err := c.Reserve(username)
	if err != nil {
		return nil, err
	}
	defer res.Release()
	return res.Wait(ctx)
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
	for c.activeGlobal+c.reservedActive < c.limits.MaxActiveGlobal {
		selectedIdx := -1
		for i, w := range c.waiters {
			if c.activePerUser[w.username]+c.reservedActivePerUser[w.username] < c.limits.MaxActivePerUser {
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
