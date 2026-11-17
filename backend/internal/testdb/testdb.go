// Package testdb 为后端测试提供进程级隔离的 Postgres schema。
//
// 每个测试包（一个 go test 进程）通过 Open 申请独立 schema：
//   - 首次申请时 DROP SCHEMA IF EXISTS ... CASCADE 清除上次运行残留，再 CREATE SCHEMA；
//   - 进程内同 schema 复用同一连接，后续调用不再重建；
//   - 连接 DSN 追加 search_path，未限定的表名全部落在本包 schema，
//     不同包并发跑测互不可见、互不污染；
//   - 会话级 advisory lock 持有到进程退出，防止两个同名测试进程互相清库。
//
// schema 采用固定包名（ut_service / ut_integration ...），运行后可直连
// TEST_DB_URL 对应的库检查该包留下现场（失败定位），下次运行自动重置。
package testdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// DefaultDSN 与 CI 的 Postgres service 保持一致；本地可用 TEST_DB_URL 覆盖。
const DefaultDSN = "host=localhost port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"

var schemaPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// MigrateError 表示 schema 已连通但建表失败：属于测试环境缺陷，调用方应判失败而非跳过。
type MigrateError struct {
	Schema string
	Err    error
}

func (e *MigrateError) Error() string {
	return fmt.Sprintf("初始化测试 schema %s 表结构失败: %v", e.Schema, e.Err)
}

func (e *MigrateError) Unwrap() error { return e.Err }

// IsMigrateError 判断错误是否来自表结构初始化（而非数据库不可达）。
func IsMigrateError(err error) bool {
	var target *MigrateError
	return errors.As(err, &target)
}

var (
	mu       sync.Mutex
	dbs      = map[string]*gorm.DB{}
	openErrs = map[string]error{}
	// 持有 advisory lock 的连接与所属连接池：后续重连会释放会话锁，必须保持存活
	pins   []*sql.Conn
	admins []*sql.DB
)

// BaseDSN 返回 TEST_DB_URL（未设置时使用 DefaultDSN）。
func BaseDSN() string {
	if v := strings.TrimSpace(os.Getenv("TEST_DB_URL")); v != "" {
		return v
	}
	return DefaultDSN
}

// Open 返回指向独立 schema 的连接；migrate 仅在本次进程首次建 schema 后执行一次。
// 连接失败或迁移失败返回错误，由调用方决定跳过还是失败。
func Open(schema string, migrate func(*gorm.DB) error) (*gorm.DB, error) {
	if !schemaPattern.MatchString(schema) {
		return nil, fmt.Errorf("非法的测试 schema 名 %q：仅允许小写字母、数字与下划线", schema)
	}
	mu.Lock()
	defer mu.Unlock()
	if db, ok := dbs[schema]; ok {
		return db, nil
	}
	if err, ok := openErrs[schema]; ok {
		return nil, err
	}
	db, err := reset(schema, migrate)
	if err != nil {
		openErrs[schema] = err
		return nil, err
	}
	dbs[schema] = db
	return db, nil
}

func reset(schema string, migrate func(*gorm.DB) error) (*gorm.DB, error) {
	admin, err := gorm.Open(postgres.Open(BaseDSN()), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		return nil, fmt.Errorf("连接测试库失败（TEST_DB_URL）: %w", err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		return nil, fmt.Errorf("获取测试库连接池失败: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adminSQL.PingContext(ctx); err != nil {
		_ = adminSQL.Close()
		return nil, fmt.Errorf("测试库不可达（TEST_DB_URL）: %w", err)
	}

	pin, err := adminSQL.Conn(context.Background())
	if err != nil {
		_ = adminSQL.Close()
		return nil, fmt.Errorf("获取 advisory lock 连接失败: %w", err)
	}
	if _, err := pin.ExecContext(ctx, "SELECT pg_advisory_lock(hashtext($1))", "unideploy_test_"+schema); err != nil {
		_ = pin.Close()
		_ = adminSQL.Close()
		return nil, fmt.Errorf("获取测试 schema 锁失败: %w", err)
	}

	quoted := `"` + schema + `"`
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + quoted + " CASCADE").Error; err != nil {
		_ = pin.Close()
		_ = adminSQL.Close()
		return nil, fmt.Errorf("清空测试 schema %s 失败: %w", schema, err)
	}
	if err := admin.Exec("CREATE SCHEMA " + quoted).Error; err != nil {
		_ = pin.Close()
		_ = adminSQL.Close()
		return nil, fmt.Errorf("创建测试 schema %s 失败: %w", schema, err)
	}

	db, err := gorm.Open(postgres.Open(withSearchPath(BaseDSN(), schema)), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		_ = pin.Close()
		_ = adminSQL.Close()
		return nil, fmt.Errorf("连接测试 schema %s 失败: %w", schema, err)
	}
	if sqlDB, err := db.DB(); err == nil {
		if err := sqlDB.PingContext(ctx); err != nil {
			_ = pin.Close()
			_ = adminSQL.Close()
			return nil, fmt.Errorf("测试 schema %s 不可达: %w", schema, err)
		}
	} else {
		_ = pin.Close()
		_ = adminSQL.Close()
		return nil, fmt.Errorf("获取测试 schema 连接池失败: %w", err)
	}
	if migrate != nil {
		if err := migrate(db); err != nil {
			_ = pin.Close()
			_ = adminSQL.Close()
			return nil, &MigrateError{Schema: schema, Err: err}
		}
	}

	admins = append(admins, adminSQL)
	pins = append(pins, pin)
	return db, nil
}

func withSearchPath(dsn, schema string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		return dsn + sep + "search_path=" + schema
	}
	return strings.TrimSpace(dsn) + " search_path=" + schema
}
