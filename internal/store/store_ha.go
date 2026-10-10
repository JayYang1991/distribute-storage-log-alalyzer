package store

import (
	"encoding/json"
	"errors"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// ================= 系统设置与高可用网络配置 =================

var keyHAConfig = []byte("ha_config")
var keyRetentionConfig = []byte("retention_config")

// SaveHAConfig 持久化保存高可用与网络配置
func (s *Store) SaveHAConfig(cfg *config.HAConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyHAConfig, data)
	})
}

// GetHAConfig 读取持久化的高可用与网络配置
func (s *Store) GetHAConfig() (*config.HAConfig, error) {
	var cfg *config.HAConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyHAConfig)
		if data == nil {
			return errors.New("ha_config not set")
		}
		return json.Unmarshal(data, &cfg)
	})
	return cfg, err
}

// SaveRetentionConfig 保存日志生命周期与磁盘水位配置
func (s *Store) SaveRetentionConfig(cfg *model.RetentionConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyRetentionConfig, data)
	})
}

// GetRetentionConfig 读取生命周期与磁盘水位配置 (带合理默认值: 默认 180 天 / 6 个月)
func (s *Store) GetRetentionConfig() (*model.RetentionConfig, error) {
	cfg := &model.RetentionConfig{
		RetentionDays:             180, // 默认保留 6 个月 (180 天)
		HighWatermarkPercent:      85,
		EmergencyWatermarkPercent: 92,
		TargetWatermarkPercent:    75,
		AutoCleanEnabled:          true,
		ExemptTags:                []string{"永久保留", "重要故障"},
	}
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyRetentionConfig)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, cfg)
	})
	return cfg, err
}
