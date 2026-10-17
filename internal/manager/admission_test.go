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

func TestAdmissionController_DeterministicCreateBurstWithWorkerBarrier(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     2,
		MaxActivePerUser:    2,
		MaxPendingQueue:     2,
		QueueWaitTimeoutSec: 10,
	}
	ctrl := NewSingleFileAdmissionController(limits)
	ctx := context.Background()

	// 1. 突发创建 4 个预留 (2 个即时槽位 + 2 个排队槽位)，此时尚无任何 worker 启动消费
	res1, err1 := ctrl.Reserve("alice")
	if err1 != nil || !res1.IsImmediate() {
		t.Fatalf("res1 预期即时预留成功，实际: %v, imm: %v", err1, res1.IsImmediate())
	}

	res2, err2 := ctrl.Reserve("alice")
	if err2 != nil || !res2.IsImmediate() {
		t.Fatalf("res2 预期即时预留成功，实际: %v, imm: %v", err2, res2.IsImmediate())
	}

	res3, err3 := ctrl.Reserve("alice")
	if err3 != nil || res3.IsImmediate() {
		t.Fatalf("res3 预期排队预留成功，实际: %v, imm: %v", err3, res3.IsImmediate())
	}

	res4, err4 := ctrl.Reserve("alice")
	if err4 != nil || res4.IsImmediate() {
		t.Fatalf("res4 预期排队预留成功，实际: %v, imm: %v", err4, res4.IsImmediate())
	}

	// 2. 尝试创建第 5 个预留 -> active(2) + pending(2) 已满 -> 必须返回 ErrQueueFull
	res5, err5 := ctrl.Reserve("alice")
	if !errors.Is(err5, ErrQueueFull) {
		t.Fatalf("超额第 5 个预留预期 ErrQueueFull，实际: %v", err5)
	}
	if res5 != nil {
		t.Fatalf("超额预留不应返回 handle")
	}

	// 此时统计计数: global 2 (reservedActive), queued 2
	g, q := ctrl.ActiveStats()
	if g != 2 || q != 2 {
		t.Fatalf("创建突发后计数异常: global=%d (预期2), queued=%d (预期2)", g, q)
	}

	// 3. 启动 Worker 屏障消费
	workerStartBarrier := make(chan struct{})
	var wg sync.WaitGroup
	ch1 := make(chan *AdmissionLease, 1)
	ch2 := make(chan *AdmissionLease, 1)
	ch3 := make(chan *AdmissionLease, 1)
	ch4 := make(chan *AdmissionLease, 1)

	wg.Add(4)
	go func() {
		defer wg.Done()
		<-workerStartBarrier
		l, err := res1.Wait(ctx)
		if err != nil {
			t.Errorf("worker 1 wait 失败: %v", err)
		}
		ch1 <- l
	}()
	go func() {
		defer wg.Done()
		<-workerStartBarrier
		l, err := res2.Wait(ctx)
		if err != nil {
			t.Errorf("worker 2 wait 失败: %v", err)
		}
		ch2 <- l
	}()
	go func() {
		defer wg.Done()
		<-workerStartBarrier
		l, err := res3.Wait(ctx)
		if err != nil {
			t.Errorf("worker 3 wait 失败: %v", err)
		}
		ch3 <- l
	}()
	go func() {
		defer wg.Done()
		<-workerStartBarrier
		l, err := res4.Wait(ctx)
		if err != nil {
			t.Errorf("worker 4 wait 失败: %v", err)
		}
		ch4 <- l
	}()

	// 释放屏障让 worker 1 和 2 消费即时租约
	close(workerStartBarrier)

	var lease1, lease2 *AdmissionLease
	select {
	case lease1 = <-ch1:
	case <-time.After(1 * time.Second):
		t.Fatalf("即时 worker 1 应已获取到租约")
	}
	select {
	case lease2 = <-ch2:
	case <-time.After(1 * time.Second):
		t.Fatalf("即时 worker 2 应已获取到租约")
	}

	select {
	case <-ch3:
		t.Fatalf("排队中的 worker 3 在前序租约未释放前不应获取到租约")
	case <-ch4:
		t.Fatalf("排队中的 worker 4 在前序租约未释放前不应获取到租约")
	case <-time.After(30 * time.Millisecond):
		// 预期正常阻塞在队列中
	}

	// 4. 释放 worker 1 租约 -> worker 3 应自动转正
	lease1.Release()
	var lease3 *AdmissionLease
	select {
	case lease3 = <-ch3:
	case <-time.After(1 * time.Second):
		t.Fatalf("worker 1 释放后 worker 3 应被调度唤醒获取租约")
	}

	// 5. 释放 worker 2 租约 -> worker 4 应自动转正
	lease2.Release()
	var lease4 *AdmissionLease
	select {
	case lease4 = <-ch4:
	case <-time.After(1 * time.Second):
		t.Fatalf("worker 2 释放后 worker 4 应被调度唤醒获取租约")
	}

	// 6. 释放剩余租约并等待全部退出
	lease3.Release()
	lease4.Release()
	wg.Wait()

	finalG, finalQ := ctrl.ActiveStats()
	if finalG != 0 || finalQ != 0 {
		t.Fatalf("全部退出后计数器必须归零: global=%d, queued=%d", finalG, finalQ)
	}
}

func TestAdmissionController_PreCancelAndRepeatedRelease(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     1,
		MaxActivePerUser:    1,
		MaxPendingQueue:     1,
		QueueWaitTimeoutSec: 5,
	}
	ctrl := NewSingleFileAdmissionController(limits)

	// 1. 预留后重复释放，验证幂等性
	res, err := ctrl.Reserve("alice")
	if err != nil {
		t.Fatalf("reserve 失败: %v", err)
	}
	res.Release()
	res.Release() // 重复释放
	res.Release()

	g, q := ctrl.ActiveStats()
	if g != 0 || q != 0 {
		t.Fatalf("重复释放后计数器不为零: global=%d, queued=%d", g, q)
	}

	// 2. 预取消 context 消费
	res2, err2 := ctrl.Reserve("bob")
	if err2 != nil {
		t.Fatalf("reserve bob 失败: %v", err2)
	}
	cancCtx, cancel := context.WithCancel(context.Background())
	cancel() // 预先取消

	l, errWait := res2.Wait(cancCtx)
	if !errors.Is(errWait, context.Canceled) {
		t.Fatalf("预取消预期返回 context.Canceled，实际: %v", errWait)
	}
	if l != nil {
		t.Fatalf("预取消不应返回租约")
	}

	g2, q2 := ctrl.ActiveStats()
	if g2 != 0 || q2 != 0 {
		t.Fatalf("预取消消费后计数器未归零: global=%d, queued=%d", g2, q2)
	}
}

func TestAdmissionController_SyncBackendMixedInterleavings(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     2,
		MaxActivePerUser:    2,
		MaxPendingQueue:     2,
		QueueWaitTimeoutSec: 5,
	}
	ctrl := NewSingleFileAdmissionController(limits)
	ctx := context.Background()

	// 后台任务预留
	backendRes, err := ctrl.Reserve("user_backend")
	if err != nil {
		t.Fatalf("backend reserve 失败: %v", err)
	}

	// 同步请求 Acquire
	syncLease, errSync := ctrl.Acquire(ctx, "user_sync")
	if errSync != nil {
		t.Fatalf("sync acquire 失败: %v", errSync)
	}

	// 验证同步 Acquire 没有抢占 backendRes 的专属预留
	backendLease, errWait := backendRes.Wait(ctx)
	if errWait != nil {
		t.Fatalf("backend wait 失败: %v", errWait)
	}

	// 此时两个活跃槽位都被正常占用
	g, _ := ctrl.ActiveStats()
	if g != 2 {
		t.Fatalf("预期 2 个活跃槽位，实际: %d", g)
	}

	syncLease.Release()
	backendLease.Release()

	gEnd, qEnd := ctrl.ActiveStats()
	if gEnd != 0 || qEnd != 0 {
		t.Fatalf("混合交织释放后计数未归零: global=%d, queued=%d", gEnd, qEnd)
	}
}

func TestAdmissionReservation_ConcurrentWaitAndIdempotency(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     2,
		MaxActivePerUser:    2,
		MaxPendingQueue:     5,
		QueueWaitTimeoutSec: 5,
	}
	ctrl := NewSingleFileAdmissionController(limits)
	ctx := context.Background()

	// 1. 即时预留并发 Wait: 10 个 goroutine 并发 Wait 同一个 reservation
	resImm, err := ctrl.Reserve("alice")
	if err != nil {
		t.Fatalf("Reserve alice 失败: %v", err)
	}

	var wg sync.WaitGroup
	leases := make([]*AdmissionLease, 10)
	errs := make([]error, 10)

	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			leases[idx], errs[idx] = resImm.Wait(ctx)
		}(i)
	}
	wg.Wait()

	var firstLease *AdmissionLease
	for i := 0; i < 10; i++ {
		if errs[i] != nil {
			t.Fatalf("并发 Wait 出现意外错误: %v", errs[i])
		}
		if leases[i] == nil {
			t.Fatalf("并发 Wait 返回 nil 租约")
		}
		if firstLease == nil {
			firstLease = leases[i]
		} else if leases[i] != firstLease {
			t.Fatalf("并发 Wait 未幂等返回同一租约句柄: %p vs %p", leases[i], firstLease)
		}
	}

	// 活跃槽位应严格且仅增加 1
	g, _ := ctrl.ActiveStats()
	if g != 1 {
		t.Fatalf("并发消费即时预留后活跃计数应为 1，实际: %d", g)
	}

	// 释放租约
	firstLease.Release()
	firstLease.Release() // 重复释放幂等
	resImm.Release()     // 预留已消费，Release 幂等 no-op

	gAfter, _ := ctrl.ActiveStats()
	if gAfter != 0 {
		t.Fatalf("释放后活跃计数应为 0，实际: %d", gAfter)
	}

	// 2. 排队预留并发 Wait: 满槽位下排队预留并发 Wait
	l1, _ := ctrl.Acquire(ctx, "holder1")
	l2, _ := ctrl.Acquire(ctx, "holder2")

	resQueued, errQ := ctrl.Reserve("bob")
	if errQ != nil {
		t.Fatalf("Reserve bob 失败: %v", errQ)
	}

	qLeases := make([]*AdmissionLease, 5)
	qErrs := make([]error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			qLeases[idx], qErrs[idx] = resQueued.Wait(ctx)
		}(i)
	}

	time.Sleep(20 * time.Millisecond)
	// 释放一个槽位唤醒排队者
	l1.Release()
	wg.Wait()

	var firstQLease *AdmissionLease
	for i := 0; i < 5; i++ {
		if qErrs[i] != nil {
			t.Fatalf("排队并发 Wait 出现意外错误: %v", qErrs[i])
		}
		if qLeases[i] == nil {
			t.Fatalf("排队并发 Wait 返回 nil 租约")
		}
		if firstQLease == nil {
			firstQLease = qLeases[i]
		} else if qLeases[i] != firstQLease {
			t.Fatalf("排队并发 Wait 未幂等返回同一租约句柄")
		}
	}

	firstQLease.Release()
	l2.Release()

	gFinal, qFinal := ctrl.ActiveStats()
	if gFinal != 0 || qFinal != 0 {
		t.Fatalf("全部清理后状态异常: global=%d, queued=%d", gFinal, qFinal)
	}
}

func TestAdmissionReservation_ReleaseVsWaitRace(t *testing.T) {
	limits := model.SingleFileAILimits{
		MaxActiveGlobal:     2,
		MaxActivePerUser:    2,
		MaxPendingQueue:     5,
		QueueWaitTimeoutSec: 5,
	}
	ctrl := NewSingleFileAdmissionController(limits)
	ctx := context.Background()

	// 50 轮并发 Release 与 Wait 交叉竞态压力测试
	for round := 0; round < 50; round++ {
		res, err := ctrl.Reserve("racer")
		if err != nil {
			t.Fatalf("round %d reserve failed: %v", round, err)
		}

		var wg sync.WaitGroup
		var lease *AdmissionLease
		var waitErr error

		wg.Add(2)
		go func() {
			defer wg.Done()
			lease, waitErr = res.Wait(ctx)
		}()
		go func() {
			defer wg.Done()
			res.Release()
		}()
		wg.Wait()

		if waitErr == nil && lease != nil {
			lease.Release()
		}

		g, q := ctrl.ActiveStats()
		if g != 0 || q != 0 {
			t.Fatalf("round %d 竞态后泄漏: global=%d, queued=%d", round, g, q)
		}
	}
}
