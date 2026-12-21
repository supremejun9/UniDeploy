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
// 同一模板多次预览只拉一次；通过 Acquire/release 租约引用计数保护并发渲染，
// Close() 在活跃租约归零后才删除临时目录，避免淘汰缓存时误删在途渲染目录。
type RemoteChartSource struct {
	fetcher ChartFetcher
	mu      sync.Mutex
	charts  map[string]*fetchedChart
	rootDir string
	// fetching 串行化同一模板的并发拉取（避免重复下载）
	fetching   map[string]*sync.WaitGroup
	activeRefs int
	closed     bool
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

// Acquire 为一次预览或接管渲染申请租约；已关闭时返回 false。
// 调用方必须配对 defer release()，最后一个租约释放且已 Close 时自动清理临时目录。
func (s *RemoteChartSource) Acquire() (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.rootDir == "" {
		return func() {}, false
	}
	s.activeRefs++
	var once sync.Once
	return func() {
		once.Do(func() {
			var removeDir string
			s.mu.Lock()
			if s.activeRefs > 0 {
				s.activeRefs--
			}
			if s.closed && s.activeRefs == 0 && s.rootDir != "" {
				removeDir = s.rootDir
				s.rootDir = ""
			}
			s.mu.Unlock()
			if removeDir != "" {
				_ = os.RemoveAll(removeDir)
			}
		})
	}, true
}

func (s *RemoteChartSource) ChartDir(ctx context.Context, templateName string) (string, error) {
	s.mu.Lock()
	if s.rootDir == "" {
		s.mu.Unlock()
		return "", fmt.Errorf("chart 缓存源已关闭")
	}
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
	rootDir := s.rootDir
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
	dir := filepath.Join(rootDir, templateName)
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
	var removeDir string
	s.mu.Lock()
	s.closed = true
	if s.activeRefs == 0 && s.rootDir != "" {
		removeDir = s.rootDir
		s.rootDir = ""
	}
	s.mu.Unlock()
	if removeDir != "" {
		return os.RemoveAll(removeDir)
	}
	return nil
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
