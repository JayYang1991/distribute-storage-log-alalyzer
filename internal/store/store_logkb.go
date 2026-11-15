package store

import (
	"encoding/json"
	"errors"
	"os"
	"sort"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

func (s *Store) SaveLogKBBundle(asset *model.LogKBBundleAsset) error {
	if asset == nil || asset.ID == "" {
		return errors.New("invalid logkb bundle asset")
	}
	data, err := json.Marshal(asset)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLogKBBundles)
		if b == nil {
			var createErr error
			b, createErr = tx.CreateBucketIfNotExists(bucketLogKBBundles)
			if createErr != nil {
				return createErr
			}
		}
		return b.Put([]byte(asset.ID), data)
	})
}

func (s *Store) GetLogKBBundle(id string) (*model.LogKBBundleAsset, error) {
	var asset model.LogKBBundleAsset
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLogKBBundles)
		if b == nil {
			return errors.New("logkb bundle not found")
		}
		v := b.Get([]byte(id))
		if v == nil {
			return errors.New("logkb bundle not found")
		}
		return json.Unmarshal(v, &asset)
	})
	if err != nil {
		return nil, err
	}
	return &asset, nil
}

func (s *Store) ListLogKBBundles() ([]*model.LogKBBundleAsset, error) {
	var list []*model.LogKBBundleAsset
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLogKBBundles)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var a model.LogKBBundleAsset
			if json.Unmarshal(v, &a) == nil {
				list = append(list, &a)
			}
			return nil
		})
	})
	if err == nil {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].CreatedAt.Equal(list[j].CreatedAt) {
				return list[i].CreatedAt.After(list[j].CreatedAt)
			}
			return list[i].ID > list[j].ID
		})
	}
	return list, err
}

func (s *Store) DeleteLogKBBundle(id string) error {
	asset, err := s.GetLogKBBundle(id)
	if err != nil {
		return err
	}
	if asset.BundlePath != "" {
		_ = os.Remove(asset.BundlePath)
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketLogKBBundles)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(id))
	})
}
