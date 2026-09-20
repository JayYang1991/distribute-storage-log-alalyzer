package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestIpcs_StandardPeriodicWithTimestamp(t *testing.T) {
	logContent := `[ date: Wed Sep 16 17:50:00 CST 2026 ]

------ Message Queues --------
key        msqid      owner      perms      used-bytes   messages    
0x00000000 0          root       660        2048         12          

------ Shared Memory Segments --------
key        shmid      owner      perms      bytes      nattch     status      
0x00000000 1001       postgres   600        104857600  10         
0x00000000 1002       root       644        5242880    2          dest

------ Semaphore Arrays --------
key        semid      owner      perms      nsems     
0x00000000 2001       postgres   600        250       
0x00000000 2002       root       666        1         

[ date: Wed Sep 16 17:51:00 CST 2026 ]

------ Message Queues --------
key        msqid      owner      perms      used-bytes   messages    
0x00000000 0          root       660        4096         25          
0x00000000 1          appuser    660        1024         5           

------ Shared Memory Segments --------
key        shmid      owner      perms      bytes      nattch     status      
0x00000000 1001       postgres   600        104857600  12         
0x00000000 1002       root       644        5242880    1          dest
0x00000000 1003       appuser    600        20971520   4          

------ Semaphore Arrays --------
key        semid      owner      perms      nsems     
0x00000000 2001       postgres   600        250       
0x00000000 2002       root       666        1         
0x00000000 2003       appuser    600        50        
`

	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "ipcs_test.log")
	if err := os.WriteFile(logFile, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	parser := &ipcsNativeParser{}
	rule := &model.ChartScriptRule{
		Interpreter: "native:ipcs",
		ID:          "chart_script_ipcs_default",
	}
	if !parser.Match(rule, logFile) {
		t.Fatalf("parser should match ipcs rule and file")
	}

	pCtx := NativeParseContext{
		TargetFilePath: logFile,
		MaxPoints:      1000,
	}

	resp, err := parser.ParseStream(context.Background(), pCtx)
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}

	if resp.XAxis.Data[0] != "2026-09-16 17:50:00" || resp.XAxis.Data[1] != "2026-09-16 17:51:00" {
		t.Fatalf("unexpected timestamps: %v", resp.XAxis.Data)
	}

	if len(resp.XAxis.LineNumbers) != len(resp.XAxis.Data) {
		t.Errorf("expected XAxis.LineNumbers length %d, got %d", len(resp.XAxis.Data), len(resp.XAxis.LineNumbers))
	}
	for _, l := range resp.XAxis.LineNumbers {
		if l <= 0 {
			t.Errorf("expected valid LineNumber > 0, got %d", l)
		}
	}

	// 验证全局总量
	var shmTotalMbSeries *model.ChartSeries
	for i := range resp.Series {
		if resp.Series[i].Group == "IPC资源总量概览" && resp.Series[i].Metric == "shm_total_mb" {
			shmTotalMbSeries = &resp.Series[i]
			break
		}
	}
	if shmTotalMbSeries == nil {
		t.Fatalf("shm_total_mb series not found in overview")
	}

	// 104857600 (100MB) + 5242880 (5MB) = 105MB
	if shmTotalMbSeries.Data[0] != 105.0 {
		t.Errorf("expected sample 0 ShmTotalMb=105.0, got %f", shmTotalMbSeries.Data[0])
	}
	// 100MB + 5MB + 20MB = 125MB
	if shmTotalMbSeries.Data[1] != 125.0 {
		t.Errorf("expected sample 1 ShmTotalMb=125.0, got %f", shmTotalMbSeries.Data[1])
	}

	// 验证各属主
	var postgresShmSeries *model.ChartSeries
	for i := range resp.Series {
		if resp.Series[i].Group == "共享内存段与容量" && resp.Series[i].Target == "postgres" && resp.Series[i].Metric == "shm_mb" {
			postgresShmSeries = &resp.Series[i]
			break
		}
	}
	if postgresShmSeries == nil {
		t.Fatalf("postgres shm_mb series not found")
	}
	if postgresShmSeries.Data[0] != 100.0 || postgresShmSeries.Data[1] != 100.0 {
		t.Errorf("expected postgres shm_mb to be 100MB, got: %v", postgresShmSeries.Data)
	}
}

func TestIpcs_IntermingledNoiseFiltering(t *testing.T) {
	noiseLog := `while true; do
  echo "[ date: $(date) ]"
  ipcs
  sleep 60
done
Sep 16 17:50:00 localhost sshd[12345]: Accepted publickey for root
[ date: 2026-09-16 18:00:00 ]
Sep 16 18:00:01 localhost kernel: [1234.567] Call Trace:
Sep 16 18:00:01 localhost kernel: [<ffffffff81123456>] dump_stack+0x19/0x1b
------ Message Queues --------
key        msqid      owner      perms      used-bytes   messages    
cat /tmp/test.log: No such file or directory
bash: line 12: unknown command
0x00000000 10         ceph       660        8192         100         

------ Shared Memory Segments --------
key        shmid      owner      perms      bytes      nattch     status      
0x00000000 501        ceph       600        536870912  8          
Invalid line with letters instead of numbers 123 abc

------ Semaphore Arrays --------
key        semid      owner      perms      nsems     
0x00000000 601        ceph       600        64        
`

	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "ipcs_noise.log")
	if err := os.WriteFile(logFile, []byte(noiseLog), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	parser := &ipcsNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 1 {
		t.Fatalf("expected 1 timestamp, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}

	// 536870912 bytes = 512 MB
	var cephShm *model.ChartSeries
	for i := range resp.Series {
		if resp.Series[i].Group == "共享内存段与容量" && resp.Series[i].Target == "ceph" && resp.Series[i].Metric == "shm_mb" {
			cephShm = &resp.Series[i]
			break
		}
	}
	if cephShm == nil {
		t.Fatalf("ceph shm series not found")
	}
	if cephShm.Data[0] != 512.0 {
		t.Errorf("expected ceph shm=512MB, got %f", cephShm.Data[0])
	}
}

func TestIpcs_ChineseLocaleDate(t *testing.T) {
	chineseLog := `[ date: 2026年 09月 16日 星期三 18:30:00 CST ]

--------- 消息队列 -----------
键        msqid      拥有者  权限     已用字节数 消息      
0x00000000 0          root       660        1024       5         

------------ 共享内存段 --------------
键        shmid      拥有者  权限     字节     连接数  状态      
0x00000000 101        mysql      600        10485760   3         

--------- 信号量数组 -----------
键        semid      拥有者  权限     nsems     
0x00000000 201        mysql      600        128       
`

	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "ipcs_cn.log")
	if err := os.WriteFile(logFile, []byte(chineseLog), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	parser := &ipcsNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 1 {
		t.Fatalf("expected 1 timestamp, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	if resp.XAxis.Data[0] != "2026-09-16 18:30:00" {
		t.Errorf("expected 2026-09-16 18:30:00, got %s", resp.XAxis.Data[0])
	}
}

func TestIpcs_ProjectionFilter(t *testing.T) {
	logContent := `[ date: 2026-09-16 19:00:00 ]
------ Shared Memory Segments --------
key        shmid      owner      perms      bytes      nattch     status      
0x00000000 1001       redis      600        1048576    1          
------ Semaphore Arrays --------
key        semid      owner      perms      nsems     
0x00000000 2001       redis      600        10        
`
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "ipcs_proj.log")
	if err := os.WriteFile(logFile, []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	parser := &ipcsNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "semaphores",
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	for _, s := range resp.Series {
		if s.Group != "信号量集与数量" {
			t.Errorf("expected only '信号量集与数量' group, got: %s", s.Group)
		}
	}
}

func TestIpcs_SummaryModeAndEmpty(t *testing.T) {
	summaryLog := `[ date: 2026-09-16 20:00:00 ]
------ Messages Status --------
allocated queues = 5
used headers = 42
used space = 20480 bytes

------ Shared Memory Status --------
segments allocated 12
pages allocated 256
pages resident  128
pages swapped   0
Swap performance: 0 attempts	 0 successes

------ Semaphore Status --------
used arrays = 16
allocated semaphores = 120

[ date: 2026-09-16 20:05:00 ]
------ Message Queues --------
key        msqid      owner      perms      used-bytes   messages    

------ Shared Memory Segments --------
key        shmid      owner      perms      bytes      nattch     status      

------ Semaphore Arrays --------
key        semid      owner      perms      nsems     
`
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "ipcs_summary.log")
	if err := os.WriteFile(logFile, []byte(summaryLog), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	parser := &ipcsNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d", len(resp.XAxis.Data))
	}

	// 验证汇总指标
	for _, s := range resp.Series {
		if s.Group == "IPC资源总量概览" {
			if s.Metric == "shm_segments" {
				if s.Data[0] != 12 || s.Data[1] != 0 {
					t.Errorf("expected shm_segments [12, 0], got %v", s.Data)
				}
			}
			if s.Metric == "sem_arrays" {
				if s.Data[0] != 16 || s.Data[1] != 0 {
					t.Errorf("expected sem_arrays [16, 0], got %v", s.Data)
				}
			}
			if s.Metric == "msg_queues" {
				if s.Data[0] != 5 || s.Data[1] != 0 {
					t.Errorf("expected msg_queues [5, 0], got %v", s.Data)
				}
			}
		}
	}
}

