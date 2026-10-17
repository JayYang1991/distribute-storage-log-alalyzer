package manager

import (
	"context"
	"errors"
	"math/rand"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestAdmissionController_SlotAndQueueLimits(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     2,
		MaxActivePerUser:    1,
		MaxPendingQueue:     2,
		QueueWaitTimeoutSec: 10,
		MaxTempBytes:        1000,
	}
	ctrl := NewSingleFileAdmissionController(limits)
	ctx := context.Background()

	// 1. 用户 alice 成功获取槽位 (全局 1/2, alice 1/1)
	leaseAlice, err := ctrl.Acquire(ctx, "alice")
	if err != nil || leaseAlice == nil {
		t.Fatalf("alice acquire 失败: %v", err)
	}

	// 2. 用户 bob 成功获取全局第 2 个槽位 (全局 2/2, bob 1/1)
	leaseBob, err := ctrl.Acquire(ctx, "bob")
	if err != nil || leaseBob == nil {
		t.Fatalf("bob acquire 失败: %v", err)
	}

	// 3. 用户 charlie 进入排队 (槽位满，排队中 1)
	waiterCharlieDone := make(chan struct{})
	var leaseCharlie *AdmissionLease
	go func() {
		l, wErr := ctrl.Acquire(ctx, "charlie")
		if wErr != nil {
			t.Errorf("charlie acquire 意外失败: %v", wErr)
		}
		leaseCharlie = l
		close(waiterCharlieDone)
	}()

	// 明确等待 charlie 已入队排队 (queued == 1)
	for i := 0; i < 500; i++ {
		_, queued := ctrl.ActiveStats()
		if queued == 1 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	// 4. 用户 david 进入排队 (槽位满，排队中 2，达排队上限)
	waiterDavidDone := make(chan struct{})
	var leaseDavid *AdmissionLease
	go func() {
		l, wErr := ctrl.Acquire(ctx, "david")
		if wErr != nil {
			t.Errorf("david acquire 意外失败: %v", wErr)
		}
		leaseDavid = l
		close(waiterDavidDone)
	}()

	// 明确等待 david 也已入队排队 (queued == 2)，严格保全 FIFO 先来后到时序
	for i := 0; i < 500; i++ {
		_, queued := ctrl.ActiveStats()
		if queued == 2 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	// 5. 用户 eva 申请，排队队列已满 (2/2) -> 立即返回 ErrQueueFull
	_, errEva := ctrl.Acquire(ctx, "eva")
	if !errors.Is(errEva, ErrQueueFull) {
		t.Errorf("队列满时预期 ErrQueueFull，实际: %v", errEva)
	}

	// 6. 释放 alice 槽位 -> charlie 应立即被唤醒并获得租约 (FIFO)
	leaseAlice.Release()
	select {
	case <-waiterCharlieDone:
		if leaseCharlie == nil {
			t.Fatalf("charlie 应成功获得租约")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("charlie 唤醒超时")
	}

	// 7. 释放 bob 槽位 -> david 应立即被唤醒并获得租约
	leaseBob.Release()
	select {
	case <-waiterDavidDone:
		if leaseDavid == nil {
			t.Fatalf("david 应成功获得租约")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("david 唤醒超时")
	}

	// 8. 释放全部租约并验证计数器归零
	leaseCharlie.Release()
	leaseDavid.Release()

	global, queued := ctrl.ActiveStats()
	if global != 0 || queued != 0 {
		t.Errorf("全部释放后状态异常: global=%d, queued=%d", global, queued)
	}
	if ctrl.UserActiveCount("alice") != 0 || ctrl.UserActiveCount("charlie") != 0 {
		t.Errorf("单用户计数未清理: %+v", ctrl.activePerUser)
	}
}

func TestAdmissionController_PreCancelledContext(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     2,
		MaxActivePerUser:    1,
		MaxPendingQueue:     2,
		QueueWaitTimeoutSec: 2,
	}
	ctrl := NewSingleFileAdmissionController(limits)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 预先取消

	lease, err := ctrl.Acquire(ctx, "user1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("预先取消的 context 预期返回 context.Canceled，实际: %v", err)
	}
	if lease != nil {
		t.Fatalf("预先取消的 context 绝不能返回租约")
	}

	global, queued := ctrl.ActiveStats()
	if global != 0 || queued != 0 {
		t.Errorf("预先取消后计数器异常: global=%d, queued=%d", global, queued)
	}
}

func TestAdmissionController_QueueTimeoutAndCancel(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     1,
		MaxActivePerUser:    1,
		MaxPendingQueue:     5,
		QueueWaitTimeoutSec: 1, // 1 秒超时
	}
	ctrl := NewSingleFileAdmissionController(limits)

	// 占满唯一槽位
	lease1, err := ctrl.Acquire(context.Background(), "user1")
	if err != nil {
		t.Fatalf("acquire failed: %v", err)
	}

	// user2 申请，超时测试
	timeoutStart := time.Now()
	_, errTimeout := ctrl.Acquire(context.Background(), "user2")
	if !errors.Is(errTimeout, ErrQueueTimeout) {
		t.Errorf("排队超时预期 ErrQueueTimeout，实际: %v", errTimeout)
	}
	if time.Since(timeoutStart) < 800*time.Millisecond {
		t.Errorf("排队超时时间过短: %v", time.Since(timeoutStart))
	}

	// user3 申请，context 取消测试
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancelErrChan := make(chan error, 1)
	go func() {
		_, cErr := ctrl.Acquire(ctxCancel, "user3")
		cancelErrChan <- cErr
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()

	err = <-cancelErrChan
	if !errors.Is(err, context.Canceled) {
		t.Errorf("主动取消预期 context.Canceled，实际: %v", err)
	}

	// 释放 user1
	lease1.Release()

	// 验证最终状态完全清零，无槽位泄漏
	global, queued := ctrl.ActiveStats()
	if global != 0 || queued != 0 {
		t.Fatalf("释放后状态异常: global=%d, queued=%d", global, queued)
	}

	// 再次申请应立即成功
	lease2, err := ctrl.Acquire(context.Background(), "user2")
	if err != nil {
		t.Fatalf("后续申请失败: %v", err)
	}
	lease2.Release()
}

func TestAdmissionController_ConcurrentGrantCancelRace(t *testing.T) {
	// 高并发争抢、随机取消/超时下的原子握手与零泄漏压测
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     3,
		MaxActivePerUser:    2,
		MaxPendingQueue:     8,
		QueueWaitTimeoutSec: 1,
	}
	ctrl := NewSingleFileAdmissionController(limits)

	const goroutines = 40
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func(id int) {
			defer wg.Done()
			user := "user_a"
			if id%3 == 1 {
				user = "user_b"
			} else if id%3 == 2 {
				user = "user_c"
			}

			// 随机生成 5ms~100ms 超时的 Context
			timeout := time.Duration(5+rand.Intn(95)) * time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()

			lease, err := ctrl.Acquire(ctx, user)
			if err == nil && lease != nil {
				// 持有 5ms~20ms 模拟处理，然后释放
				time.Sleep(time.Duration(5+rand.Intn(15)) * time.Millisecond)
				lease.Release()
				// 重复释放验证幂等性
				lease.Release()
			}
		}(i)
	}

	wg.Wait()

	// 验证所有并发结束后，槽位与排队计数器准确归零
	ctrl.mu.Lock()
	if ctrl.activeGlobal != 0 {
		t.Errorf("并发测试后 activeGlobal 泄漏: %d", ctrl.activeGlobal)
	}
	if len(ctrl.waiters) != 0 {
		t.Errorf("并发测试后 waiters 泄漏: %d", len(ctrl.waiters))
	}
	if len(ctrl.activePerUser) != 0 {
		t.Errorf("并发测试后 activePerUser 泄漏: %+v", ctrl.activePerUser)
	}
	ctrl.mu.Unlock()

	// 验证后续申请能立即正常工作
	finalLease, err := ctrl.Acquire(context.Background(), "user_final")
	if err != nil {
		t.Fatalf("并发后申请槽位失败: %v", err)
	}
	finalLease.Release()
}

func TestAdmissionController_TempBytesTracker(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxTempBytes: 1024, // 1KB 上限
	}
	ctrl := NewSingleFileAdmissionController(limits)

	tracker := ctrl.AcquireTempTracker()

	// 写入 500 bytes -> 成功
	if err := tracker.AddBytes(500); err != nil {
		t.Fatalf("写入 500 bytes 失败: %v", err)
	}
	if tracker.CurrentAllocated() != 500 {
		t.Errorf("预期当前已分配 500，实际: %d", tracker.CurrentAllocated())
	}

	// 再写入 600 bytes -> 超过 1024 上限 -> 返回 ErrTempExhausted
	err := tracker.AddBytes(600)
	if !errors.Is(err, ErrTempExhausted) {
		t.Fatalf("预期 ErrTempExhausted，实际: %v", err)
	}

	// 释放 tracker
	tracker.Release()
	tracker.Release() // 幂等释放

	// 释放后检查配额已归零
	ctrl.mu.Lock()
	if ctrl.currentTempBytes != 0 {
		t.Errorf("释放后 currentTempBytes 预期为 0，实际: %d", ctrl.currentTempBytes)
	}
	ctrl.mu.Unlock()

	// 再次写入 1000 bytes -> 此时空间充足，成功
	tracker2 := ctrl.AcquireTempTracker()
	if err := tracker2.AddBytes(1000); err != nil {
		t.Fatalf("tracker2 写入 1000 bytes 失败: %v", err)
	}
	tracker2.Release()
}

func TestServer_ZeroValuedConstructionSafe(t *testing.T) {
	// 验证即使 Server 为零值构造 (未调用 NewServer)，并发调用 getAdmissionController 也绝对安全
	var s Server
	const goroutines = 20
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			ctrl := s.getAdmissionController()
			if ctrl == nil {
				t.Errorf("getAdmissionController 返回 nil")
				return
			}
			limits := ctrl.Limits()
			if limits.MaxActiveGlobal <= 0 || limits.MaxActivePerUser <= 0 || limits.MaxPendingQueue <= 0 {
				t.Errorf("零值 Server 归一化配额异常: %+v", limits)
			}
		}()
	}

	wg.Wait()
}
