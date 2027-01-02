package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// SaveAPIToken 保存或更新独立 API Token
func (s *Store) SaveAPIToken(token *model.APIToken) error {
	if token == nil || token.ID == "" {
		return errors.New("token 或 token.ID 不能为空")
	}
	data, err := json.Marshal(token)
	if err != nil {
		return fmt.Errorf("序列化 API Token 失败: %w", err)
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketAPITokens)
		if err != nil {
			return err
		}
		return b.Put([]byte(token.ID), data)
	})
}

// GetAPITokenByID 根据 ID 查询 API Token
func (s *Store) GetAPITokenByID(id string) (*model.APIToken, error) {
	var tok *model.APIToken
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAPITokens)
		if b == nil {
			return errors.New("api token not found")
		}
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("api token not found")
		}
		return json.Unmarshal(data, &tok)
	})
	return tok, err
}

// GetAPITokenByName 根据 Token 独立命名查询 API Token
func (s *Store) GetAPITokenByName(name string) (*model.APIToken, error) {
	var matched *model.APIToken
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAPITokens)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var tok model.APIToken
			if err := json.Unmarshal(v, &tok); err == nil {
				if tok.Name == name {
					matched = &tok
					return nil
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if matched == nil {
		return nil, errors.New("api token not found")
	}
	return matched, nil
}

// GetAPITokenByHash 根据 Token 的 SHA-256 哈希值查询
func (s *Store) GetAPITokenByHash(hash string) (*model.APIToken, error) {
	var matched *model.APIToken
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAPITokens)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var tok model.APIToken
			if err := json.Unmarshal(v, &tok); err == nil {
				if tok.TokenHash == hash {
					matched = &tok
					return nil
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if matched == nil {
		return nil, errors.New("api token not found")
	}
	return matched, nil
}

// ListAPITokens 列出所有 API Token
func (s *Store) ListAPITokens() ([]*model.APIToken, error) {
	var list []*model.APIToken
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAPITokens)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var tok model.APIToken
			if err := json.Unmarshal(v, &tok); err == nil {
				list = append(list, &tok)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 懒同步实际存储用量
	for _, tok := range list {
		if tok.UsedStorageBytes == 0 {
			if usage, err := s.CalculateUserStorageUsage(tok.Name); err == nil && usage > 0 {
				tok.UsedStorageBytes = usage
				_ = s.SaveAPIToken(tok)
			}
		}
	}
	return list, nil
}

// DeleteAPIToken 根据 ID 删除 API Token
func (s *Store) DeleteAPIToken(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAPITokens)
		return b.Delete([]byte(id))
	})
}

// UpdateAPITokenLastUsed 更新 Token 的最后使用时间
func (s *Store) UpdateAPITokenLastUsed(id string, t time.Time) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAPITokens)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("api token not found")
		}
		var tok model.APIToken
		if err := json.Unmarshal(data, &tok); err != nil {
			return err
		}
		tok.LastUsedAt = &t
		updatedData, err := json.Marshal(tok)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), updatedData)
	})
}
