package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// ================= 节点管理 =================

func (s *Store) SaveNode(n *model.Node) error {
	data, err := json.Marshal(n)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.Put([]byte(n.ID), data)
	})
}

func (s *Store) GetNode(id string) (*model.Node, error) {
	var n *model.Node
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("node not found")
		}
		return json.Unmarshal(data, &n)
	})
	return n, err
}

// GetNodeByAddr 根据 IP 和 Port 查询业务组件节点 (以 IP+端口 作为唯一标识)
func (s *Store) GetNodeByAddr(ip string, port int) (*model.Node, error) {
	var matched *model.Node
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		if b == nil {
			return errors.New("bucket not found")
		}
		return b.ForEach(func(k, v []byte) error {
			var n model.Node
			if err := json.Unmarshal(v, &n); err == nil {
				if n.Role == "worker" && n.IP == ip && n.Port == port {
					matched = &n
					return errors.New("found")
				}
			}
			return nil
		})
	})
	if matched != nil {
		if usage, err := s.CalculateNodeStorageUsage(matched.ID); err == nil {
			matched.StorageUsedBytes = usage
		}
		return matched, nil
	}
	if err != nil && err.Error() != "found" {
		return nil, err
	}
	return nil, errors.New("node not found")
}

// CalculateNodeStorageUsage 统计指定业务节点上保存的日志归档总字节数
func (s *Store) CalculateNodeStorageUsage(nodeID string) (int64, error) {
	var totalBytes int64
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var a model.LogArchive
			if err := json.Unmarshal(v, &a); err == nil {
				if a.StorageNodeID == nodeID {
					totalBytes += a.Size
				}
			}
			return nil
		})
	})
	return totalBytes, err
}

// ListArchivesByNode 查询属于指定节点的所有日志归档包
func (s *Store) ListArchivesByNode(nodeID string) ([]*model.LogArchive, error) {
	var list []*model.LogArchive
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketArchives)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var a model.LogArchive
			if err := json.Unmarshal(v, &a); err == nil {
				if a.StorageNodeID == nodeID {
					normalizeArchive(&a)
					list = append(list, &a)
				}
			}
			return nil
		})
	})
	return list, err
}

func (s *Store) ListNodes() ([]*model.Node, error) {
	var list []*model.Node
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.ForEach(func(k, v []byte) error {
			var n model.Node
			if err := json.Unmarshal(v, &n); err == nil {
				list = append(list, &n)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 动态填充各节点的存储日志大小
	for _, n := range list {
		if usage, err := s.CalculateNodeStorageUsage(n.ID); err == nil {
			n.StorageUsedBytes = usage
		}
	}
	return list, nil
}

func (s *Store) DeleteNode(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		return b.Delete([]byte(id))
	})
}

// DeleteNodeByAddr 根据 IP 和 Port 删除节点
func (s *Store) DeleteNodeByAddr(ip string, port int) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketNodes)
		if b == nil {
			return nil
		}
		var toDelete [][]byte
		_ = b.ForEach(func(k, v []byte) error {
			var n model.Node
			if err := json.Unmarshal(v, &n); err == nil {
				if n.Role == "worker" && n.IP == ip && (port <= 0 || n.Port == port) {
					toDelete = append(toDelete, k)
				}
			}
			return nil
		})
		for _, k := range toDelete {
			_ = b.Delete(k)
		}
		return nil
	})
}

// DecommissionNode 将节点从活跃列表删除并写入注销/下线黑名单，防止其心跳自动复活
func (s *Store) DecommissionNode(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		bNodes := tx.Bucket(bucketNodes)
		var nodeMeta string
		if bNodes != nil {
			data := bNodes.Get([]byte(id))
			if data != nil {
				var n model.Node
				if err := json.Unmarshal(data, &n); err == nil {
					nodeMeta = fmt.Sprintf("%s:%d", n.IP, n.Port)
				}
			}
			_ = bNodes.Delete([]byte(id))
		}
		b := tx.Bucket(bucketDecommissionedNodes)
		if b != nil {
			val := time.Now().Format(time.RFC3339)
			if nodeMeta != "" {
				val = val + "|" + nodeMeta
			}
			return b.Put([]byte(id), []byte(val))
		}
		return nil
	})
}

// IsNodeDecommissioned 检查节点是否属于已注销节点
func (s *Store) IsNodeDecommissioned(id string) bool {
	var decommissioned bool
	_ = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketDecommissionedNodes)
		if b != nil && b.Get([]byte(id)) != nil {
			decommissioned = true
		}
		return nil
	})
	return decommissioned
}

// ClearDecommissionedNode 清理节点的注销标记（当用户显式重新部署/添加该节点时调用）
func (s *Store) ClearDecommissionedNode(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketDecommissionedNodes)
		if b != nil {
			return b.Delete([]byte(id))
		}
		return nil
	})
}

// ClearDecommissionedByAddr 根据 IP 地址与可选端口清理历史注销记录（支持多盘端口与多种 ID 命名格式）
func (s *Store) ClearDecommissionedByAddr(host string, ports ...int) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil
	}
	hostUnderscore := strings.ReplaceAll(host, ".", "_")
	hostHyphen := strings.ReplaceAll(host, ".", "-")

	portMap := make(map[int]bool)
	for _, p := range ports {
		if p > 0 {
			portMap[p] = true
		}
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketDecommissionedNodes)
		if b == nil {
			return nil
		}

		var toDelete [][]byte
		_ = b.ForEach(func(k, v []byte) error {
			kStr := string(k)
			vStr := string(v)

			matchesHost := strings.Contains(kStr, host) ||
				strings.Contains(kStr, hostUnderscore) ||
				strings.Contains(kStr, hostHyphen) ||
				strings.Contains(vStr, host)

			if !matchesHost {
				return nil
			}

			if len(portMap) == 0 {
				toDelete = append(toDelete, k)
				return nil
			}

			matchedPort := strings.HasPrefix(kStr, "node_")
			if !matchedPort {
				for p := range portMap {
					pSuffix1 := fmt.Sprintf("_%d", p)
					pSuffix2 := fmt.Sprintf(":%d", p)
					pSuffix3 := fmt.Sprintf("-%d", p)
					if strings.Contains(kStr, pSuffix1) || strings.Contains(kStr, pSuffix3) ||
						strings.Contains(vStr, pSuffix1) || strings.Contains(vStr, pSuffix2) {
						matchedPort = true
						break
					}
				}
			}

			if matchedPort {
				toDelete = append(toDelete, k)
			}
			return nil
		})

		for _, k := range toDelete {
			_ = b.Delete(k)
		}
		return nil
	})
}
