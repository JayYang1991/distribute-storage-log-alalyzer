package store

import (
	"encoding/json"
	"sort"

	"dist-log-analyzer/internal/model"

	bolt "go.etcd.io/bbolt"
)

var (
	embeddingModelsBucket = []byte("embedding_models_v1")
	teiDeploymentsBucket  = []byte("tei_deployments_v1")
)

// SaveEmbeddingModel 保存或更新 Embedding 模型资产元数据
func (s *Store) SaveEmbeddingModel(asset *model.EmbeddingModelAsset) error {
	if asset == nil || asset.ID == "" {
		return nil
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(embeddingModelsBucket)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(asset)
		if err != nil {
			return err
		}
		return b.Put([]byte(asset.ID), raw)
	})
}

// GetEmbeddingModel 按 ID 读取 Embedding 模型资产
func (s *Store) GetEmbeddingModel(id string) (*model.EmbeddingModelAsset, error) {
	var out *model.EmbeddingModelAsset
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(embeddingModelsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get([]byte(id))
		if len(raw) == 0 {
			return nil
		}
		var item model.EmbeddingModelAsset
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		out = &item
		return nil
	})
	return out, err
}

// ListEmbeddingModels 列出所有已注册的 Embedding 模型资产（按创建时间倒序）
func (s *Store) ListEmbeddingModels() ([]*model.EmbeddingModelAsset, error) {
	var list []*model.EmbeddingModelAsset
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(embeddingModelsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var item model.EmbeddingModelAsset
			if err := json.Unmarshal(v, &item); err == nil {
				list = append(list, &item)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list, nil
}

// DeleteEmbeddingModel 删除指定的 Embedding 模型资产记录
func (s *Store) DeleteEmbeddingModel(id string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(embeddingModelsBucket)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(id))
	})
}

// SaveTEIDeployment 保存或更新 TEI 部署实例状态
func (s *Store) SaveTEIDeployment(dep *model.TEIDeployment) error {
	if dep == nil || dep.ID == "" {
		return nil
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(teiDeploymentsBucket)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(dep)
		if err != nil {
			return err
		}
		return b.Put([]byte(dep.ID), raw)
	})
}

// GetTEIDeployment 按 ID 读取 TEI 部署实例
func (s *Store) GetTEIDeployment(id string) (*model.TEIDeployment, error) {
	var out *model.TEIDeployment
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(teiDeploymentsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get([]byte(id))
		if len(raw) == 0 {
			return nil
		}
		var item model.TEIDeployment
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		out = &item
		return nil
	})
	return out, err
}

// ListTEIDeployments 列出所有 TEI 部署实例
func (s *Store) ListTEIDeployments() ([]*model.TEIDeployment, error) {
	var list []*model.TEIDeployment
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(teiDeploymentsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var item model.TEIDeployment
			if err := json.Unmarshal(v, &item); err == nil {
				list = append(list, &item)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
	return list, nil
}

// DeleteTEIDeployment 删除指定的 TEI 部署记录
func (s *Store) DeleteTEIDeployment(id string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(teiDeploymentsBucket)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(id))
	})
}
