// reencrypt 敏感字段加密密钥轮换工具（R02 代码配套，密钥轮换运维操作由人执行）。
//
// 用法：
//
//	OLD_ENCRYPT_KEY=<旧密钥> NEW_ENCRYPT_KEY=<新密钥> DATABASE_URL=<DSN> \
//	  go run ./cmd/reencrypt --dry-run   # 先校验全部加密字段可用旧密钥解密
//	  go run ./cmd/reencrypt             # 正式执行（单事务回写）
//
// DATABASE_URL 为 key=value 空格分隔的 PostgreSQL DSN，与后端 config.DSN 同格式，
// 例：host=localhost port=5432 user=unideploy password=xxx dbname=unideploy sslmode=disable
package main

import (
	"flag"
	"fmt"
	"os"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/internal/reencrypt"
)

func main() {
	dryRun := flag.Bool("dry-run", false, "只校验旧密钥可解密性，不写库")
	flag.Parse()

	oldKey, newKey := os.Getenv("OLD_ENCRYPT_KEY"), os.Getenv("NEW_ENCRYPT_KEY")
	if oldKey == "" || newKey == "" {
		fmt.Fprintln(os.Stderr, "必须设置 OLD_ENCRYPT_KEY 与 NEW_ENCRYPT_KEY 环境变量")
		os.Exit(1)
	}
	if oldKey == newKey {
		fmt.Fprintln(os.Stderr, "新密钥不得与旧密钥相同")
		os.Exit(1)
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "必须设置 DATABASE_URL 环境变量（key=value DSN，与后端 config.DSN 同格式）")
		os.Exit(1)
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "连接数据库失败:", err)
		os.Exit(1)
	}

	mode := "重加密"
	if *dryRun {
		mode = "dry-run 校验"
	}
	fmt.Printf("开始密钥轮换%s...\n", mode)
	count, err := reencrypt.Run(db, oldKey, newKey, *dryRun)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s失败（库未做任何变更）: %v\n", mode, err)
		os.Exit(1)
	}
	if *dryRun {
		fmt.Printf("dry-run 通过：%d 行加密字段均可用旧密钥解密，可去掉 --dry-run 正式执行\n", count)
		return
	}
	fmt.Printf("重加密完成：%d 行已用新密钥回写（单事务提交）。请更新 SECRET_ENCRYPT_KEY 并重启服务\n", count)
}
