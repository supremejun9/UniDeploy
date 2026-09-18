// Package artifact 制品库存储抽象：初版本地文件系统（容器内挂载 PVC 即可），
// 预留 OSS/S3 后端扩展点。
package artifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var ErrUnsupportedStorage = errors.New("不支持的存储后端")

// Storage 制品存储接口
type Storage interface {
	// Save 保存制品并返回大小与 SHA256
	Save(ctx context.Context, key string, r io.Reader) (size int64, sha256Hex string, err error)
	// Open 打开制品（下载）
	Open(ctx context.Context, key string) (io.ReadSeekCloser, error)
	// Delete 删除制品
	Delete(ctx context.Context, key string) error
}

// LocalStorage 本地文件系统存储
type LocalStorage struct {
	root string
}

// NewStorage 按类型构造存储；backend 为 "local"（storagePath 为根目录）
// OSS/S3 后端预留：传入 oss:// 前缀或 type=oss 时返回 ErrUnsupportedStorage
func NewStorage(backend string, storagePath string) (Storage, error) {
	switch strings.ToLower(backend) {
	case "", "local":
		root := strings.TrimSpace(storagePath)
		if root == "" {
			root = "/var/lib/unideploy/artifacts"
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			return nil, fmt.Errorf("创建制品存储目录失败: %w", err)
		}
		return &LocalStorage{root: root}, nil
	case "oss", "s3":
		// TODO: 接入对象存储后端（保留扩展点）
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedStorage, backend)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedStorage, backend)
	}
}

// safeKey 防路径穿越
func safeKey(key string) (string, error) {
	clean := filepath.Clean("/" + strings.TrimPrefix(key, "/"))
	if strings.Contains(clean, "..") {
		return "", fmt.Errorf("非法的存储路径: %s", key)
	}
	return strings.TrimPrefix(clean, "/"), nil
}

// Root 返回本地存储根目录（磁盘用量指标扫描用）；仅 LocalStorage 实现
func (s *LocalStorage) Root() string { return s.root }

func (s *LocalStorage) path(key string) (string, error) {
	clean, err := safeKey(key)
	if err != nil {
		return "", err
	}
	full := filepath.Join(s.root, clean)
	// 双重校验：不逃逸出根目录
	if !strings.HasPrefix(full, filepath.Clean(s.root)+string(os.PathSeparator)) {
		return "", fmt.Errorf("非法的存储路径: %s", key)
	}
	return full, nil
}

func (s *LocalStorage) Save(ctx context.Context, key string, r io.Reader) (int64, string, error) {
	full, err := s.path(key)
	if err != nil {
		return 0, "", err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return 0, "", err
	}
	tmp := full + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, "", err
	}
	hasher := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, hasher), r)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return 0, "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return 0, "", err
	}
	if err := os.Rename(tmp, full); err != nil {
		_ = os.Remove(tmp)
		return 0, "", err
	}
	return size, hex.EncodeToString(hasher.Sum(nil)), nil
}

func (s *LocalStorage) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	full, err := s.path(key)
	if err != nil {
		return nil, err
	}
	return os.Open(full)
}

func (s *LocalStorage) Delete(ctx context.Context, key string) error {
	full, err := s.path(key)
	if err != nil {
		return err
	}
	err = os.Remove(full)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
