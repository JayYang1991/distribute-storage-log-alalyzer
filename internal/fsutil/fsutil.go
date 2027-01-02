package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// FileSHA256 computes the lowercase hex SHA-256 digest of the file at path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CopyFile copies src to dst with mode, ensuring dst's parent directory exists and checking close errors.
func CopyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	clErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return clErr
}

// SwapBinaryAtomic backs up currentBin to binBak (if present), atomically renames tmpBin onto
// currentBin, and ensures executable permissions. If replacing currentBin fails, it attempts
// to restore binBak best-effort and returns the original error (with any rollback error wrapped).
func SwapBinaryAtomic(tmpBin, currentBin, binBak string) error {
	if err := os.Chmod(tmpBin, 0755); err != nil {
		return fmt.Errorf("chmod temp binary failed: %w", err)
	}
	backedUp := false
	if _, err := os.Stat(currentBin); err == nil {
		if err := os.Rename(currentBin, binBak); err != nil {
			return fmt.Errorf("backup current binary failed: %w", err)
		}
		backedUp = true
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat current binary failed: %w", err)
	}

	if err := os.Rename(tmpBin, currentBin); err != nil {
		if backedUp {
			if rbErr := os.Rename(binBak, currentBin); rbErr != nil {
				return fmt.Errorf("replace binary failed (%w); rollback failed (%v)", err, rbErr)
			}
		}
		return fmt.Errorf("replace binary failed: %w", err)
	}
	if err := os.Chmod(currentBin, 0755); err != nil {
		return fmt.Errorf("chmod replaced binary failed: %w", err)
	}
	return nil
}

// KeyedMutex provides reference-counted per-key mutual exclusion without unbounded map growth.
type KeyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	mu  sync.Mutex
	ref int
}

// Lock acquires the mutex associated with key and returns an unlock function.
func (m *KeyedMutex) Lock(key string) func() {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = make(map[string]*keyedLock)
	}
	l, ok := m.locks[key]
	if !ok {
		l = &keyedLock{}
		m.locks[key] = l
	}
	l.ref++
	m.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		m.mu.Lock()
		l.ref--
		if l.ref <= 0 {
			delete(m.locks, key)
		}
		m.mu.Unlock()
	}
}
