package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"

	"golang.org/x/crypto/bcrypt"
)

func setupTestStore(t *testing.T) (*Store, func()) {
	tmpDir, err := os.MkdirTemp("", "store_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	s, err := NewStore(cfg)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to create store: %v", err)
	}

	cleanup := func() {
		s.Close()
		os.RemoveAll(tmpDir)
	}
	return s, cleanup
}

func TestStore_UserCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. 验证默认管理员存在
	admin, err := s.GetUserByUsername("admin")
	if err != nil || admin == nil {
		t.Fatalf("default admin user missing: %v", err)
	}
	if admin.Role != "admin" {
		t.Errorf("admin role expected, got %s", admin.Role)
	}
	// 验证密码哈希正确
	if err := bcrypt.CompareHashAndPassword([]byte(admin.PasswordHash), []byte("admin123")); err != nil {
		t.Errorf("admin password hash mismatch: %v", err)
	}

	// 2. 创建新用户
	hash, err := bcrypt.GenerateFromPassword([]byte("alice_pass_123"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("failed to hash password: %v", err)
	}
	newUser := &model.User{
		Username:         "alice",
		Role:             "user",
		PasswordHash:     string(hash),
		SpaceQuotaBytes:  10 * 1024 * 1024, // 10MB 配额
		UsedStorageBytes: 0,
		CreatedAt:        time.Now(),
	}
	if err := s.SaveUser(newUser); err != nil {
		t.Fatalf("SaveUser failed: %v", err)
	}

	// 3. 读取用户
	alice, err := s.GetUserByUsername("alice")
	if err != nil || alice == nil {
		t.Fatalf("GetUserByUsername failed: %v", err)
	}
	if alice.Username != "alice" || alice.Role != "user" {
		t.Errorf("alice user data mismatch")
	}

	// 4. 用户列表查询
	users, err := s.ListUsers()
	if err != nil {
		t.Fatalf("ListUsers failed: %v", err)
	}
	if len(users) < 3 { // admin, user (default), alice
		t.Errorf("expected at least 3 users, got %d", len(users))
	}

	// 5. 禁止删除默认 admin
	if err := s.DeleteUser("admin"); err == nil {
		t.Errorf("expected error when deleting admin, got nil")
	}

	// 6. 删除 alice
	if err := s.DeleteUser("alice"); err != nil {
		t.Fatalf("DeleteUser alice failed: %v", err)
	}

	_, err = s.GetUserByUsername("alice")
	if err == nil {
		t.Errorf("expected error getting deleted alice, got nil")
	}
}

func TestStore_UserStorageQuotaAndDirectoryIsolation(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	username := "bob"
	bob := &model.User{
		Username:         username,
		Role:             "user",
		SpaceQuotaBytes:  5 * 1024 * 1024, // 5MB
		UsedStorageBytes: 0,
		CreatedAt:        time.Now(),
	}
	if err := s.SaveUser(bob); err != nil {
		t.Fatalf("SaveUser failed: %v", err)
	}

	// 1. 验证用户目录生成与隔离路径
	if err := s.EnsureUserDirectories(username); err != nil {
		t.Fatalf("EnsureUserDirectories failed: %v", err)
	}

	archiveDir := s.GetUserArchiveDir(username)
	extractDir := s.GetUserExtractDir(username, "arc_123")

	if _, err := os.Stat(archiveDir); os.IsNotExist(err) {
		t.Errorf("archive dir was not created: %s", archiveDir)
	}
	if extractDir == "" {
		t.Errorf("extract dir is empty")
	}

	// 2. 模拟写入 2MB 假日志文件
	testFile := filepath.Join(archiveDir, "sample.log")
	twoMB := make([]byte, 2*1024*1024)
	if err := os.WriteFile(testFile, twoMB, 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}

	// 3. 计算用户真实存储使用量
	usage, err := s.CalculateUserStorageUsage(username)
	if err != nil {
		t.Fatalf("CalculateUserStorageUsage failed: %v", err)
	}
	if usage < 2*1024*1024 {
		t.Errorf("expected >= 2MB usage, got %d", usage)
	}

	// 4. 配额检查通过 (尝试增加 2MB，累计 4MB <= 5MB)
	if err := s.CheckUserQuota(username, 2*1024*1024); err != nil {
		t.Errorf("CheckUserQuota should pass, but failed: %v", err)
	}

	// 5. 配额超限拦截 (尝试增加 4MB，累计 6MB > 5MB)
	if err := s.CheckUserQuota(username, 4*1024*1024); err == nil {
		t.Errorf("expected quota exceeded error, got nil")
	}

	// 6. 增量存储调整 AdjustUserStorageUsage
	if err := s.AdjustUserStorageUsage(username, 1024); err != nil {
		t.Fatalf("AdjustUserStorageUsage failed: %v", err)
	}

	updatedBob, _ := s.GetUserByUsername(username)
	if updatedBob.UsedStorageBytes <= 0 {
		t.Errorf("expected updated UsedStorageBytes > 0, got %d", updatedBob.UsedStorageBytes)
	}
}
