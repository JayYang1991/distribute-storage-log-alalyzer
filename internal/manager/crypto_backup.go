package manager

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"dist-log-analyzer/internal/config"

	"golang.org/x/crypto/pbkdf2"
)

const (
	BackupMagicConfig = "DLA_CONFIG_BACKUP_ENC"
	BackupMagicUser   = "DLA_USER_BACKUP_ENC"
	BackupMagic       = BackupMagicConfig
	BackupAlgorithm   = "AES-256-GCM"
	BackupKDF         = "PBKDF2-HMAC-SHA256"
	BackupIterations  = 100000
	SaltLength        = 16
	NonceLength       = 12
)

// EncryptedBackupEnvelope 工业级加密备份自描述安全信封
type EncryptedBackupEnvelope struct {
	Magic      string `json:"magic"`
	Version    int    `json:"version"`
	Algorithm  string `json:"algorithm"`
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
	TotalUsers int    `json:"total_users,omitempty"`
	TotalItems int    `json:"total_items,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
	ExportedAt string `json:"exported_at"`
}

// EncryptBackupPayload 使用 AES-256-GCM 与 PBKDF2 高强度加密备份明文
func EncryptBackupPayload(plaintext []byte, password string, totalItems int) (*EncryptedBackupEnvelope, error) {
	return EncryptBackupPayloadWithMagic(plaintext, password, totalItems, BackupMagicConfig)
}

// EncryptBackupPayloadWithMagic 使用指定的 Magic 标头加密备份明文
func EncryptBackupPayloadWithMagic(plaintext []byte, password string, totalItems int, magic string) (*EncryptedBackupEnvelope, error) {
	if len(password) < 6 {
		return nil, errors.New("备份加密口令长度不得少于 6 位")
	}
	if magic == "" {
		magic = BackupMagicConfig
	}

	salt := make([]byte, SaltLength)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, fmt.Errorf("生成密码加盐失败: %w", err)
	}

	key := pbkdf2.Key([]byte(password), salt, BackupIterations, 32, sha256.New)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("初始化 AES 密码器失败: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化 GCM 模式失败: %w", err)
	}

	nonce := make([]byte, NonceLength)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("生成 Nonce 失败: %w", err)
	}

	// 绑定 magic 作为认证额外数据 (AAD)，提供不可篡改安全保障
	ciphertext := gcm.Seal(nil, nonce, plaintext, []byte(magic))

	return &EncryptedBackupEnvelope{
		Magic:      magic,
		Version:    1,
		Algorithm:  BackupAlgorithm,
		KDF:        BackupKDF,
		Iterations: BackupIterations,
		Salt:       hex.EncodeToString(salt),
		Nonce:      hex.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ciphertext),
		TotalUsers: totalItems,
		TotalItems: totalItems,
		AppVersion: config.DisplayVersion(),
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// DecryptBackupPayload 解密加密备份信封
func DecryptBackupPayload(envelope *EncryptedBackupEnvelope, password string) ([]byte, error) {
	if envelope == nil {
		return nil, errors.New("备份信封为空")
	}
	if envelope.Magic != BackupMagicConfig && envelope.Magic != BackupMagicUser {
		return nil, fmt.Errorf("无效的备份文件标识: %s", envelope.Magic)
	}
	if envelope.Algorithm != BackupAlgorithm {
		return nil, fmt.Errorf("不支持的加密算法: %s", envelope.Algorithm)
	}
	if strings.TrimSpace(password) == "" {
		return nil, errors.New("解密口令不能为空")
	}

	salt, err := hex.DecodeString(envelope.Salt)
	if err != nil || len(salt) == 0 {
		return nil, errors.New("解析备份盐值失败")
	}

	nonce, err := hex.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) != NonceLength {
		return nil, errors.New("解析备份 Nonce 失败")
	}

	ciphertext, err := base64.StdEncoding.DecodeString(envelope.Ciphertext)
	if err != nil || len(ciphertext) == 0 {
		return nil, errors.New("解析密文数据失败")
	}

	iters := envelope.Iterations
	if iters <= 0 {
		iters = BackupIterations
	}

	key := pbkdf2.Key([]byte(password), salt, iters, 32, sha256.New)

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("初始化 AES 密码器失败: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化 GCM 模式失败: %w", err)
	}

	plaintext, err := gcm.Open(nil, nonce, ciphertext, []byte(envelope.Magic))
	if err != nil {
		return nil, errors.New("解密失败: 备份口令错误或备份文件已被篡改")
	}

	return plaintext, nil
}

// IsEncryptedBackup 快速预检字节流是否为加密备份信封
func IsEncryptedBackup(raw []byte) bool {
	var probe struct {
		Magic string `json:"magic"`
	}
	if err := json.Unmarshal(raw, &probe); err == nil && (probe.Magic == BackupMagicConfig || probe.Magic == BackupMagicUser) {
		return true
	}
	return false
}
