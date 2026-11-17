// artifact-migrate 制品存储 local→S3 一次性迁移工具（P1-5 切换配套）。
//
// 以 DB artifacts 记录为对账锚点（storage_key/size/sha256），把本地 PVC 目录
// 复制进制品桶并逐对象强校验；幂等可重跑（桶内已一致即跳过）。
// 不删除任何本地文件：PVC 保留为回滚数据源，孤儿文件只计数。
//
// 用法（在挂载了 PVC 与可连 DB/MinIO 的环境中执行，如一次性 Job/容器）：
//
//	DATABASE_URL='host=... port=5432 user=unideploy password=... dbname=unideploy sslmode=prefer' \
//	ARTIFACT_STORAGE_DIR=/var/lib/unideploy/artifacts \
//	S3_ENDPOINT=unideploy-minio:9000 S3_ACCESS_KEY=... S3_SECRET_KEY=... \
//	  artifact-migrate --dry-run      # 规划：列出将复制的对象与不一致项，不写入
//	  artifact-migrate                # 正式迁移（复制 + 逐对象 sha256 校验）
//	  artifact-migrate --verify-only  # 只校验桶内对象与记录一致，不写入（切换后复核用）
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/internal/artifact"
	"github.com/unideploy/unideploy/internal/artifactmigrate"
)

type artifactRow struct {
	StorageKey string `gorm:"column:storage_key"`
	Size       int64  `gorm:"column:size"`
	SHA256     string `gorm:"column:sha256"`
}

// buildDest 从环境变量构造目标 S3 存储（变量名与后端 config 同名，便于同环境复用）
func buildDest() (artifact.Storage, error) {
	secure := os.Getenv("S3_SECURE")
	return artifact.NewS3Storage(artifact.S3Options{
		Endpoint:  os.Getenv("S3_ENDPOINT"),
		AccessKey: os.Getenv("S3_ACCESS_KEY"),
		SecretKey: os.Getenv("S3_SECRET_KEY"),
		Bucket:    strings.TrimSpace(os.Getenv("S3_BUCKET_ARTIFACTS")),
		Secure:    strings.EqualFold(secure, "true") || secure == "1",
	})
}

func main() {
	dryRun := flag.Bool("dry-run", false, "只规划不写入：统计将复制的对象与桶内不一致项")
	verifyOnly := flag.Bool("verify-only", false, "只校验桶内对象与 DB 记录一致，不写入")
	workers := flag.Int("workers", 4, "并发 worker 数")
	timeout := flag.Duration("timeout", 2*time.Hour, "总超时")
	flag.Parse()

	if *dryRun && *verifyOnly {
		fmt.Fprintln(os.Stderr, "--dry-run 与 --verify-only 不可同时使用")
		os.Exit(1)
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "必须设置 DATABASE_URL 环境变量（key=value DSN，与后端 config.DSN 同格式）")
		os.Exit(1)
	}
	root := os.Getenv("ARTIFACT_STORAGE_DIR")
	if root == "" {
		root = "/var/lib/unideploy/artifacts"
	}

	src, err := artifact.NewStorage("local", root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "本地存储不可用:", err)
		os.Exit(1)
	}
	dest, err := buildDest()
	if err != nil {
		fmt.Fprintln(os.Stderr, "目标 S3 存储不可用:", err)
		os.Exit(1)
	}
	if s3, ok := dest.(*artifact.S3Storage); ok {
		if err := s3.EnsureBucket(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, "制品桶不可用:", err)
			os.Exit(1)
		}
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "连接数据库失败:", err)
		os.Exit(1)
	}
	var rows []artifactRow
	if err := db.WithContext(context.Background()).
		Table("artifacts").
		Select("storage_key", "size", "sha256").
		Where("deleted_at IS NULL").
		Find(&rows).Error; err != nil {
		fmt.Fprintln(os.Stderr, "读取制品记录失败:", err)
		os.Exit(1)
	}
	records := make([]artifactmigrate.Record, 0, len(rows))
	for _, row := range rows {
		records = append(records, artifactmigrate.Record{
			Key: row.StorageKey, Size: row.Size, SHA256: row.SHA256,
		})
	}

	mode := "迁移"
	switch {
	case *dryRun:
		mode = "dry-run 规划"
	case *verifyOnly:
		mode = "verify-only 校验"
	}
	fmt.Printf("开始制品 %s：%d 条记录，源目录 %s\n", mode, len(records), root)

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	res := artifactmigrate.Run(ctx, src, dest, root, records, artifactmigrate.Options{
		DryRun: *dryRun, VerifyOnly: *verifyOnly, Workers: *workers,
	})

	fmt.Printf("结果：总记录 %d | 已复制 %d | 跳过(桶内一致) %d | 重拷(修复不一致) %d | 桶内缺失 %d | 本地缺失 %d | 桶内不一致 %d | 孤儿文件 %d | 错误 %d\n",
		res.Total, res.Copied, res.Skipped, res.Recopied, res.MissingDest, res.MissingLocal, len(res.Mismatch), res.Orphans, len(res.Errors))
	for _, m := range res.Mismatch {
		fmt.Println("不一致:", m)
	}
	for _, e := range res.Errors {
		fmt.Println("错误:", e)
	}
	if !res.OK(*verifyOnly) {
		fmt.Fprintln(os.Stderr, mode+"未通过，请先解决上述问题")
		os.Exit(1)
	}
	switch {
	case *dryRun:
		fmt.Println("dry-run 通过：以上为将执行的复制清单，去掉 --dry-run 正式执行")
	case *verifyOnly:
		fmt.Println("verify-only 通过：桶内全部对象与 DB 记录一致")
	default:
		fmt.Println("迁移完成：可切换 ARTIFACT_STORAGE_BACKEND=s3 并重启平台；PVC 保留为回滚数据源")
	}
}
