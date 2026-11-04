package database

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/config"
	"github.com/unideploy/unideploy/migrations"
	"github.com/unideploy/unideploy/pkg/logger"
)

// 生产 DB_AUTO_MIGRATE=false 的 SQL 迁移执行器：替代人工 psql。
//
// 语义：
//   - 版本表 schema_migrations 记录已应用版本，按文件名前缀版本号升序只执行未应用文件
//   - 每文件单事务原子应用：DDL 与版本记录同事务提交，失败整体回滚、版本不落库，
//     因此不存在 golang-migrate 的 dirty 半执行状态，重启后直接重放
//   - 多语句支持走 Postgres simple query 协议：整文件作为单条消息由服务器端解析，
//     CREATE TABLE + CREATE INDEX、$$ 函数体、字符串内分号都天然正确
//     （psycopg 风格 multi-statement；pgx 默认 extended protocol 不支持单 Exec 多语句）
//   - 含 CREATE INDEX CONCURRENTLY 的文件不能进事务块：自动降级为逐语句非事务执行，
//     失败即报错返回（版本不记录），迁移脚本全部幂等，重启重放安全；
//     CIC 执行后校验 indisvalid——中断残留的 INVALID 同名索引会挡住重放落库，
//     避免坏索引随"重放成功"永久留存
//   - 会话级 advisory lock 互斥：滚动更新多副本同时启动时后到者阻塞等待，不并发竞争
//
// 存量库（人工 psql 已建表但无版本表）首次开启时重放全部历史迁移——迁移脚本
// 全部 IF NOT EXISTS / IF EXISTS 幂等，重放无副作用，此后版本表接管增量。

var (
	// migrationFileName 迁移文件名规范：0001_init.sql → version=1
	migrationFileName = regexp.MustCompile(`^(\d+)_.+\.sql$`)
	// concurrentIndexRe 含 CONCURRENTLY 的迁移文件不能包事务（Postgres 限制）
	concurrentIndexRe = regexp.MustCompile(`(?i)\bCONCURRENTLY\b`)
	// concurrentIndexNameRe 从语句提取 CREATE INDEX CONCURRENTLY 的索引名
	// （裸名/双引号/方括号引用三种形态）；非 CIC 的 CREATE INDEX 不匹配
	concurrentIndexNameRe = regexp.MustCompile(
		`(?i)\bCREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"([^"]+)"|\[([^\]]+)\]|([A-Za-z_][\w$]*))`)
)

// migrationLockKey advisory lock 键（会话级）。写死常量而非 hashtext()：
// 服务器端哈希函数无跨版本稳定性承诺，固定键让所有副本与运维会话互斥于同一把锁
const migrationLockKey = 0x5544424D // "UDBM"（UniDeploy Backend Migrations）

// lockPollInterval try-lock 轮询间隔。不用 pg_advisory_lock 阻塞排队的原因：
// 排队者驻留在 Postgres 锁队列中，会被持锁会话执行的 CREATE INDEX CONCURRENTLY
// 的等待集卷入，滚动更新双副本同启时形成 deadlock 误判（服务端 1s deadlock_timeout
// 触发杀掉等待方）；轮询让等待者对锁管理器不可见，互斥语义不变
const lockPollInterval = 200 * time.Millisecond

// migrationTimeout 全量重放（存量库首次开启 44+ 个文件，含 CONCURRENTLY 索引构建）的预算
const migrationTimeout = 10 * time.Minute

// RunMigrations 用当前配置的数据库连接执行内嵌迁移。AutoMigrate 优先于本函数：
// 调用方（cmd/server）保证两者互斥，AutoMigrate=true 时不会走到这里
func RunMigrations(cfg *config.Config) error {
	_, _, err := RunMigrationsFS(migrations.FS, ".", config.DSN(cfg))
	return err
}

// RunMigrationsFS 在 fsys 的 dir 下按文件名升序执行未应用迁移，返回本次应用/跳过数。
// fsys 抽象让测试可注入 fstest.MapFS 构造失败场景（embed FS 为生产路径）
func RunMigrationsFS(fsys fs.FS, dir string, dsn string) (applied int, skipped int, err error) {
	list, err := loadMigrations(fsys, dir)
	if err != nil {
		return 0, 0, err
	}

	// simple protocol：整文件单条 Query 消息交服务器解析（见包注释）；与 GORM 池隔离，
	// 只影响本执行器的连接行为。default_query_exec_mode 由 pgx.ParseConfig 消费
	cc, err := pgx.ParseConfig(dsn + " default_query_exec_mode=simple_protocol")
	if err != nil {
		return 0, 0, fmt.Errorf("解析迁移库 DSN 失败: %w", err)
	}
	db := stdlib.OpenDB(*cc)
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), migrationTimeout)
	defer cancel()

	// 单连接执行全程：advisory lock 绑定会话，锁与迁移语句必须落在同一连接上
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("获取迁移连接失败: %w", err)
	}
	defer func() {
		// 锁随连接关闭自动释放，这里显式解锁只为连接可能被池复用的场景兜底
		unlockCtx, unlockCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer unlockCancel()
		_, _ = conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1)", migrationLockKey)
		_ = conn.Close()
	}()

	// try-lock 轮询获取迁移互斥锁（原因见 lockPollInterval 注释）
	var locked bool
	waitLog := time.Now()
	for {
		if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", migrationLockKey).Scan(&locked); err != nil {
			return 0, 0, fmt.Errorf("获取迁移 advisory lock 失败: %w", err)
		}
		if locked {
			break
		}
		if time.Since(waitLog) > 5*time.Second {
			logger.L.Info("迁移 advisory lock 被其他副本持有，轮询等待中")
			waitLog = time.Now()
		}
		select {
		case <-ctx.Done():
			return 0, 0, fmt.Errorf("等待迁移 advisory lock 超时: %w", ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}

	if _, err := conn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    BIGINT PRIMARY KEY,
			name       TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`); err != nil {
		return 0, 0, fmt.Errorf("创建版本表 schema_migrations 失败: %w", err)
	}

	appliedSet, err := appliedVersions(ctx, conn)
	if err != nil {
		return 0, 0, err
	}
	if len(appliedSet) == 0 {
		logger.L.Info("版本表为空：空库全量执行，或存量库（人工 psql 时代）首次开启——迁移脚本全部幂等，重放安全")
	}

	for _, m := range list {
		if appliedSet[m.version] {
			skipped++
			continue
		}
		if err := applyMigration(ctx, conn, m); err != nil {
			return applied, skipped, fmt.Errorf("迁移 %04d_%s 执行失败: %w", m.version, m.name, err)
		}
		applied++
		logger.L.Info("迁移已应用", zap.Int64("version", m.version), zap.String("name", m.name))
	}
	logger.L.Info("SQL 迁移执行完成", zap.Int("applied", applied), zap.Int("skipped", skipped))
	return applied, skipped, nil
}

type migration struct {
	version int64
	name    string
	body    []byte
}

// loadMigrations 读取并校验迁移文件集：命名必须规范（未应用的文件名解析不出
// 版本号会被静默跳过，比报错更危险），按版本号升序去重后返回
func loadMigrations(fsys fs.FS, dir string) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("读取迁移目录失败: %w", err)
	}
	seen := map[int64]string{}
	var list []migration
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		groups := migrationFileName.FindStringSubmatch(e.Name())
		if groups == nil {
			return nil, fmt.Errorf("迁移文件 %s 命名不符 NNNN_name.sql 规范", e.Name())
		}
		version, err := strconv.ParseInt(groups[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("迁移文件 %s 版本号非法: %w", e.Name(), err)
		}
		if prev, dup := seen[version]; dup {
			return nil, fmt.Errorf("迁移版本 %04d 重复：%s 与 %s", version, prev, e.Name())
		}
		seen[version] = e.Name()
		body, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("读取迁移文件 %s 失败: %w", e.Name(), err)
		}
		list = append(list, migration{version: version, name: e.Name(), body: body})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].version < list[j].version })
	if len(list) == 0 {
		// 空集必须报错而非静默成功：目录缺失/命名错配时"无事可做"会让
		// DB_MIGRATE_ENABLED=true 的部署带着未迁移的 schema 起服务
		return nil, fmt.Errorf("迁移目录 %s 下没有任何迁移文件（缺目录或命名不符 NNNN_name.sql）", dir)
	}
	return list, nil
}

func appliedVersions(ctx context.Context, conn *sql.Conn) (map[int64]bool, error) {
	rows, err := conn.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("读取已应用版本失败: %w", err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("读取已应用版本失败: %w", err)
		}
		out[v] = true
	}
	return out, rows.Err()
}

func applyMigration(ctx context.Context, conn *sql.Conn, m migration) error {
	if concurrentIndexRe.Match(m.body) {
		return applyNonTransaction(ctx, conn, m)
	}
	return applyInTransaction(ctx, conn, m)
}

// applyInTransaction 常规路径：整文件一次 Exec（simple protocol 服务器端解析多语句）
// 与版本记录同事务提交，任一失败整体回滚
func applyInTransaction(ctx context.Context, conn *sql.Conn, m migration) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, string(m.body)); err != nil {
		return fmt.Errorf("语句执行失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO schema_migrations (version, name) VALUES ($1, $2)", m.version, m.name); err != nil {
		return fmt.Errorf("记录版本失败: %w", err)
	}
	return tx.Commit()
}

// applyNonTransaction CONCURRENTLY 路径：CREATE INDEX CONCURRENTLY 不能在事务块内
// 运行，逐语句执行；版本记录在语句全部成功后单独写入——执行与记录间的间隙崩溃
// 会触发重启重放，迁移幂等（IF NOT EXISTS）故无害。
// CIC 执行成功后逐个校验索引有效性：CIC 被中断会残留 indisvalid=false 的同名
// 索引，IF NOT EXISTS 只查名字存在性，重放会"成功"跳过并把版本落库，INVALID
// 索引永久留存（优化器不用但写入持续维护）——校验失败报错，版本不落库
func applyNonTransaction(ctx context.Context, conn *sql.Conn, m migration) error {
	for i, stmt := range strings.Split(string(m.body), ";") {
		trimmed := strings.TrimSpace(stmt)
		if trimmed == "" {
			continue
		}
		if _, err := conn.ExecContext(ctx, trimmed); err != nil {
			return fmt.Errorf("第 %d 条语句失败: %w", i+1, err)
		}
		if idx := concurrentIndexName(trimmed); idx != "" {
			if err := verifyConcurrentIndex(ctx, conn, idx); err != nil {
				return fmt.Errorf("第 %d 条语句: %w", i+1, err)
			}
		}
	}
	if _, err := conn.ExecContext(ctx,
		"INSERT INTO schema_migrations (version, name) VALUES ($1, $2)", m.version, m.name); err != nil {
		return fmt.Errorf("记录版本失败: %w", err)
	}
	return nil
}

// concurrentIndexName 提取语句中 CREATE INDEX CONCURRENTLY 的索引名；
// 非 CIC 语句返回空串（普通 CREATE INDEX 随事务回滚，无 invalid 残留问题）
func concurrentIndexName(stmt string) string {
	groups := concurrentIndexNameRe.FindStringSubmatch(stmt)
	if groups == nil {
		return ""
	}
	for _, g := range groups[1:] {
		if g != "" {
			return g
		}
	}
	return ""
}

// verifyConcurrentIndex 校验同名索引存在且 indisvalid：无行（不存在）或任一
// invalid 均视为失败，错误信息给出修复动作（DROP 后重试迁移）
func verifyConcurrentIndex(ctx context.Context, conn *sql.Conn, index string) error {
	var valid bool
	if err := conn.QueryRowContext(ctx,
		`SELECT COALESCE(bool_and(i.indisvalid), false)
		   FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		  WHERE c.relname = $1`, index).Scan(&valid); err != nil {
		return fmt.Errorf("校验索引 %s 有效性失败: %w", index, err)
	}
	if !valid {
		return fmt.Errorf("索引 %s 不存在或无效（indisvalid=false，CONCURRENTLY 构建曾被中断的残留），"+
			"请执行 DROP INDEX IF EXISTS %s 后重试迁移", index, index)
	}
	return nil
}
