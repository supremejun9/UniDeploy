package takeover

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ChartSource 提供通用模板 chart 的本地目录（渲染必须在本地文件系统进行）。
// 实现方负责把 chart 拉到临时目录并清理。
type ChartSource interface {
	// ChartDir 返回 templateName 对应 chart 的本地目录（同一模板进程内缓存复用）
	ChartDir(ctx context.Context, templateName string) (string, error)
	// Close 清理全部临时文件
	Close() error
}

// ChartFetcher 抽象从远端下载单个文件（GitLab 仓库实现）
type ChartFetcher interface {
	// Download 拉取 chart 内相对路径文件内容
	Download(ctx context.Context, templateName, relPath string) ([]byte, error)
	// ListFiles 列出 chart 内全部文件（相对路径）
	ListFiles(ctx context.Context, templateName string) ([]string, error)
}

// fetchedChart 已拉取的 chart
type fetchedChart struct {
	dir      string
	refCount int
}

// RemoteChartSource 从远端（GitLab）拉取 chart 到本地临时目录，按模板名缓存。
// 同一模板多次预览只拉一次；临时目录在 Close 时统一清理。
type RemoteChartSource struct {
	fetcher ChartFetcher
	mu      sync.Mutex
	charts  map[string]*fetchedChart
	rootDir string
	// fetching 串行化同一模板的并发拉取（避免重复下载）
	fetching map[string]*sync.WaitGroup
}

func NewRemoteChartSource(fetcher ChartFetcher) (*RemoteChartSource, error) {
	root, err := os.MkdirTemp("", "helm-charts-*")
	if err != nil {
		return nil, fmt.Errorf("创建 chart 临时目录失败: %w", err)
	}
	return &RemoteChartSource{
		fetcher:  fetcher,
		charts:   map[string]*fetchedChart{},
		rootDir:  root,
		fetching: map[string]*sync.WaitGroup{},
	}, nil
}

func (s *RemoteChartSource) ChartDir(ctx context.Context, templateName string) (string, error) {
	s.mu.Lock()
	if fc, ok := s.charts[templateName]; ok {
		fc.refCount++
		dir := fc.dir
		s.mu.Unlock()
		return dir, nil
	}
	// 同模板并发拉取：后者等待前者完成
	wg, waiting := s.fetching[templateName]
	if !waiting {
		wg = &sync.WaitGroup{}
		wg.Add(1)
		s.fetching[templateName] = wg
	}
	s.mu.Unlock()
	if waiting {
		wg.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		if fc, ok := s.charts[templateName]; ok {
			fc.refCount++
			return fc.dir, nil
		}
		return "", fmt.Errorf("chart %s 拉取失败", templateName)
	}
	defer func() {
		s.mu.Lock()
		wg.Done()
		delete(s.fetching, templateName)
		s.mu.Unlock()
	}()

	files, err := s.fetcher.ListFiles(ctx, templateName)
	if err != nil {
		return "", fmt.Errorf("列出模板 %s 文件失败: %w", templateName, err)
	}
	dir := filepath.Join(s.rootDir, templateName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for _, relPath := range files {
		content, err := s.fetcher.Download(ctx, templateName, relPath)
		if err != nil {
			return "", fmt.Errorf("下载模板文件 %s 失败: %w", relPath, err)
		}
		target := filepath.Join(dir, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(target, content, 0o644); err != nil {
			return "", err
		}
	}
	s.mu.Lock()
	s.charts[templateName] = &fetchedChart{dir: dir, refCount: 1}
	s.mu.Unlock()
	return dir, nil
}

func (s *RemoteChartSource) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.RemoveAll(s.rootDir)
}

// LocalChartSource 本地 chart 目录源（测试/模板已在本地的场景）
type LocalChartSource struct {
	// BaseDir 下 templateName 即子目录名
	BaseDir string
}

func (s *LocalChartSource) ChartDir(ctx context.Context, templateName string) (string, error) {
	dir := filepath.Join(s.BaseDir, templateName)
	if _, err := os.Stat(filepath.Join(dir, "Chart.yaml")); err != nil {
		return "", fmt.Errorf("模板 %s 不存在: %w", templateName, err)
	}
	return dir, nil
}

func (s *LocalChartSource) Close() error { return nil }
