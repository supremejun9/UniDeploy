// Package artifactmigrate 制品 local→S3 一次性迁移：以 DB artifacts 记录为对账锚点
// （storage_key/size/sha256），把本地存储目录复制进制品桶并逐对象校验。
// 只迁移 DB 有记录的 key；本地目录中的多余文件只统计为孤儿，不做任何删除，
// PVC 在切换后保留为回滚数据源。
package artifactmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/unideploy/unideploy/internal/artifact"
)

// Record DB artifacts 行的对账字段（storage_key/size/sha256）
type Record struct {
	Key    string
	Size   int64
	SHA256 string
}

// Options 运行选项
type Options struct {
	// DryRun 只规划不写入：统计桶内缺失/不一致，不执行复制
	DryRun bool
	// VerifyOnly 只校验：桶内每个记录 key 的对象必须与记录一致，任何缺失/不一致记入结果
	VerifyOnly bool
	// Workers 并发 worker 数（<=0 取 4）
	Workers int
}

// Result 迁移/校验结果；Copied/Skipped/Recopied 为已发生的动作
type Result struct {
	Total        int
	Copied       int
	Skipped      int      // 桶内已存在且 sha256/大小与记录一致
	Recopied     int      // 桶内存在但内容不一致，已重新覆盖
	MissingLocal int      // 记录存在但本地文件缺失
	MissingDest  int      // DryRun/VerifyOnly 下桶内缺失（migrate 模式该情况会复制）
	Mismatch     []string // 桶内对象与记录 sha256/大小不一致
	Orphans      int      // 本地目录存在但 DB 无记录的文件（含 .tmp 残留）
	Errors       []string
}

// OK 迁移/校验是否可判定成功：无错误、无内容不一致、无本地缺失；
// verify-only 额外要求桶内无缺失（migrate 模式缺失即复制目标，不算失败）
func (r *Result) OK(verifyOnly bool) bool {
	if len(r.Errors) > 0 || len(r.Mismatch) > 0 || r.MissingLocal > 0 {
		return false
	}
	if verifyOnly && r.MissingDest > 0 {
		return false
	}
	return true
}

type destState int

const (
	destMissing destState = iota
	destMatch
	destDiff
)

// Run 执行迁移/校验。src 为本地存储（LocalStorage），dest 为目标存储（S3Storage）；
// root 为本地目录根，仅用于孤儿文件统计
func Run(ctx context.Context, src artifact.Storage, dest artifact.Storage, root string, records []Record, opt Options) *Result {
	res := &Result{Total: len(records)}
	if opt.Workers <= 0 {
		opt.Workers = 4
	}

	known := make(map[string]struct{}, len(records))
	for _, rec := range records {
		known[rec.Key] = struct{}{}
	}
	// 目录不存在/不可读不视为错误：逐条复制会暴露缺失，孤儿统计尽力而为
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		if _, ok := known[rel]; !ok {
			res.Orphans++
		}
		return nil
	})

	jobs := make(chan Record)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < opt.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rec := range jobs {
				process(ctx, src, dest, rec, opt, res, &mu)
			}
		}()
	}
produce:
	for _, rec := range records {
		select {
		case jobs <- rec:
		case <-ctx.Done():
			break produce
		}
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		res.Errors = append(res.Errors, "中断: "+err.Error())
	}
	return res
}

func process(ctx context.Context, src, dest artifact.Storage, rec Record, opt Options, res *Result, mu *sync.Mutex) {
	// 本地文件必须存在：DB 记录是对账锚点，本地缺失属数据不一致（回滚方向同理）
	if err := checkLocal(ctx, src, rec.Key); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			mu.Lock()
			res.MissingLocal++
			mu.Unlock()
			return
		}
		mu.Lock()
		res.Errors = append(res.Errors, fmt.Sprintf("%s: 读取本地文件失败: %v", rec.Key, err))
		mu.Unlock()
		return
	}

	state, destSHA, destSize, err := destObjectState(ctx, dest, rec)
	if err != nil {
		mu.Lock()
		res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", rec.Key, err))
		mu.Unlock()
		return
	}
	switch state {
	case destMatch:
		mu.Lock()
		res.Skipped++
		mu.Unlock()
	case destMissing:
		if opt.DryRun || opt.VerifyOnly {
			mu.Lock()
			res.MissingDest++
			mu.Unlock()
			return
		}
		if err := copyOne(ctx, src, dest, rec); err != nil {
			mu.Lock()
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", rec.Key, err))
			mu.Unlock()
			return
		}
		mu.Lock()
		res.Copied++
		mu.Unlock()
	default: // destDiff
		if opt.DryRun || opt.VerifyOnly {
			mu.Lock()
			res.Mismatch = append(res.Mismatch, fmt.Sprintf(
				"%s: 桶内 sha256=%s size=%d，记录 sha256=%s size=%d",
				rec.Key, destSHA, destSize, rec.SHA256, rec.Size))
			mu.Unlock()
			return
		}
		if err := copyOne(ctx, src, dest, rec); err != nil {
			mu.Lock()
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", rec.Key, err))
			mu.Unlock()
			return
		}
		mu.Lock()
		res.Recopied++
		mu.Unlock()
	}
}

// checkLocal 确认本地文件存在且可读（只开关一次，不传输）
func checkLocal(ctx context.Context, src artifact.Storage, key string) error {
	f, err := src.Open(ctx, key)
	if err != nil {
		return err
	}
	return f.Close()
}

// destObjectState 探测桶内对象与记录的一致性
func destObjectState(ctx context.Context, dest artifact.Storage, rec Record) (destState, string, int64, error) {
	obj, err := dest.Open(ctx, rec.Key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return destMissing, "", 0, nil
		}
		return destMissing, "", 0, fmt.Errorf("读取桶内对象失败: %w", err)
	}
	defer obj.Close()
	h := sha256.New()
	n, err := io.Copy(h, obj)
	if err != nil {
		return destMissing, "", 0, fmt.Errorf("桶内对象校验流失败: %w", err)
	}
	sha := hex.EncodeToString(h.Sum(nil))
	if sha == rec.SHA256 && n == rec.Size {
		return destMatch, sha, n, nil
	}
	return destDiff, sha, n, nil
}

// copyOne 从本地复制到目标并强校验：Save 返回的 size/sha256 必须与 DB 记录一致，
// 不一致按错误上报（DB 是锚点，静默接受会把坏数据带进新后端）
func copyOne(ctx context.Context, src, dest artifact.Storage, rec Record) error {
	f, err := src.Open(ctx, rec.Key)
	if err != nil {
		return fmt.Errorf("打开本地文件失败: %w", err)
	}
	defer f.Close()
	size, sha, err := dest.Save(ctx, rec.Key, f)
	if err != nil {
		return fmt.Errorf("写入目标存储失败: %w", err)
	}
	if sha != rec.SHA256 || size != rec.Size {
		return fmt.Errorf("复制后校验不一致: 记录 sha256=%s size=%d，实际 sha256=%s size=%d",
			rec.SHA256, rec.Size, sha, size)
	}
	return nil
}
