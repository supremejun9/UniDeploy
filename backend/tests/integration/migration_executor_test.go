package integration

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/unideploy/unideploy/migrations"
	"github.com/unideploy/unideploy/pkg/database"
)

// 迁移执行器集成测试：复用 drift 测试的独立库模式（DROP/CREATE 独立数据库，
// 管理操作走 TestMain 的 testDB 连接），每用例互不污染

// migrateTestDSN 基于 TEST_DB_URL 派生指向 dbname 的 DSN
func migrateTestDSN(t *testing.T, dbname string) string {
	t.Helper()
	base := os.Getenv("TEST_DB_URL")
	if base == "" {
		base = "host=127.0.0.1 port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"
	}
	return strings.Replace(base, "dbname=test_db", "dbname="+dbname, 1)
}

// freshMigrateDB 建独立库并返回已连接的 *sql.DB，用例结束自动清理
func freshMigrateDB(t *testing.T, dbname string) *sql.DB {
	t.Helper()
	for attempt := 1; attempt <= 3; attempt++ {
		if err := testDB.Exec("DROP DATABASE IF EXISTS " + dbname + " WITH (FORCE)").Error; err == nil &&
			testDB.Exec("CREATE DATABASE "+dbname).Error == nil {
			break
		}
		if attempt == 3 {
			t.Fatalf("创建独立库 %s 失败", dbname)
		}
		time.Sleep(time.Second)
	}
	cc, err := pgx.ParseConfig(migrateTestDSN(t, dbname))
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cc)
	t.Cleanup(func() {
		_ = db.Close()
		_ = testDB.Exec("DROP DATABASE IF EXISTS " + dbname + " WITH (FORCE)").Error
	})
	return db
}

func countMigrations(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	n := 0
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("查询 %s 失败: %v", query, err)
	}
	return n
}

func TestMigrateExecutorAdoptsAutoMigrateSchema(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	db := freshMigrateDB(t, "migrator_adopt")
	legacy, err := gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO environments (id, name, k8s_cluster_url, k8s_kubeconfig, argocd_url, argocd_token, registry_url, is_production)
		VALUES ('00000000-0000-0000-0000-000000000511', 'legacy-dev', '', '', '', '', '', false),
		('00000000-0000-0000-0000-000000000512', 'legacy-prod', '', '', '', '', '', false)`); err != nil {
		t.Fatal(err)
	}
	applied, skipped, err := database.RunMigrationsFS(migrations.FS, ".", migrateTestDSN(t, "migrator_adopt"))
	if err != nil {
		t.Fatalf("存量 AutoMigrate 库接管失败: %v", err)
	}
	if applied == 0 || skipped != 0 {
		t.Fatalf("首次接管 applied=%d skipped=%d", applied, skipped)
	}
	if n := countMigrations(t, db, "SELECT count(*) FROM environments WHERE name='legacy-dev' AND NOT is_production"); n != 1 {
		t.Fatal("普通环境数据应保留")
	}
	if n := countMigrations(t, db, "SELECT count(*) FROM environments WHERE name='legacy-prod' AND is_production"); n != 1 {
		t.Fatal("历史 0015 迁移应执行生产环境回填")
	}
	applied2, skipped2, err := database.RunMigrationsFS(migrations.FS, ".", migrateTestDSN(t, "migrator_adopt"))
	if err != nil || applied2 != 0 || skipped2 != applied {
		t.Fatalf("二次启动应全部跳过: applied=%d skipped=%d err=%v", applied2, skipped2, err)
	}
}

func TestMigrateExecutorFreshAndIdempotent(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	db := freshMigrateDB(t, "migrator_a")
	dsn := migrateTestDSN(t, "migrator_a")

	applied, skipped, err := database.RunMigrationsFS(migrations.FS, ".", dsn)
	if err != nil {
		t.Fatalf("空库全量执行失败: %v", err)
	}
	if applied == 0 || skipped != 0 {
		t.Fatalf("空库首次执行应 applied>0/skipped=0，实际 applied=%d skipped=%d", applied, skipped)
	}
	if total := countMigrations(t, db, "SELECT COUNT(*) FROM schema_migrations"); total != applied {
		t.Fatalf("版本表行数 %d 与 applied %d 不一致", total, applied)
	}

	// 多语句文件产物抽验：0039 单 Exec 多 ALTER、0042 建表+索引、0044 建表+唯一索引
	for _, probe := range []string{
		"SELECT 1 FROM information_schema.columns WHERE table_name='pipelines' AND column_name='variables'",
		"SELECT 1 FROM information_schema.tables WHERE table_name='pipeline_nodes'",
		"SELECT 1 FROM pg_indexes WHERE indexname='uk_pipeline_approvals_node_run'",
		"SELECT 1 FROM pg_indexes WHERE indexname='idx_pipeline_run_nodes_status'", // 0042 第二条索引（多语句次序）
	} {
		if n := countMigrations(t, db, "SELECT COUNT(*) FROM ("+probe+") q"); n != 1 {
			t.Fatalf("多语句迁移产物缺失: %s", probe)
		}
	}

	// 二次执行：全部跳过，版本表行数不变
	applied2, skipped2, err := database.RunMigrationsFS(migrations.FS, ".", dsn)
	if err != nil {
		t.Fatalf("二次执行失败: %v", err)
	}
	if applied2 != 0 || skipped2 != applied {
		t.Fatalf("二次执行应全跳过，实际 applied=%d skipped=%d（首次 applied=%d）", applied2, skipped2, applied)
	}
}

// TestMigrateExecutorFailFast 中途失败报错且不跳过：事务文件失败回滚、版本不落库，
// 修复后重放成功（脏状态自愈，无需人工 force）
func TestMigrateExecutorFailFast(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	db := freshMigrateDB(t, "migrator_b")
	dsn := migrateTestDSN(t, "migrator_b")

	broken := fstest.MapFS{
		"0001_good.sql": &fstest.MapFile{Data: []byte("CREATE TABLE IF NOT EXISTS migrator_t1 (id INT PRIMARY KEY);")},
		"0002_bad.sql":  &fstest.MapFile{Data: []byte("INSERT INTO migrator_missing_table VALUES (1);")},
		// CONCURRENTLY 文件走非事务路径：第一条成功、第二条失败
		"0003_conc.sql": &fstest.MapFile{Data: []byte("CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_migrator_t1_id ON migrator_t1 (id); INSERT INTO migrator_missing_table VALUES (1);")},
	}

	applied, _, err := database.RunMigrationsFS(broken, ".", dsn)
	if err == nil {
		t.Fatal("坏迁移应返回错误，实际执行成功")
	}
	if !strings.Contains(err.Error(), "0002_bad.sql") {
		t.Fatalf("错误信息应定位失败文件，实际: %v", err)
	}
	if applied != 1 {
		t.Fatalf("0001 应已应用，实际 applied=%d", applied)
	}
	// 0001 提交、0002 回滚：t1 存在；0002/0003 版本不落库（不跳过，可重放）
	if n := countMigrations(t, db, `SELECT COUNT(*) FROM information_schema.tables WHERE table_name='migrator_t1'`); n != 1 {
		t.Fatal("已提交的 0001 产物 migrator_t1 应存在")
	}
	if n := countMigrations(t, db, "SELECT COUNT(*) FROM schema_migrations WHERE version IN (2, 3)"); n != 0 {
		t.Fatal("失败迁移的版本不得记录（记录即跳过，违背 fail-fast）")
	}

	// 修复 0002/0003 后重放：从失败版本继续而非从头开始
	fixed := fstest.MapFS{
		"0001_good.sql": &fstest.MapFile{Data: []byte("CREATE TABLE IF NOT EXISTS migrator_t1 (id INT PRIMARY KEY);")},
		"0002_bad.sql":  &fstest.MapFile{Data: []byte("INSERT INTO migrator_t1 VALUES (1);")},
		"0003_conc.sql": &fstest.MapFile{Data: []byte("CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_migrator_t1_id ON migrator_t1 (id);")},
	}
	applied, _, err = database.RunMigrationsFS(fixed, ".", dsn)
	if err != nil {
		t.Fatalf("修复后重放失败: %v", err)
	}
	if applied != 2 {
		t.Fatalf("重放应只执行 0002/0003，实际 applied=%d", applied)
	}
	if n := countMigrations(t, db, "SELECT COUNT(*) FROM schema_migrations"); n != 3 {
		t.Fatalf("版本表应有 3 行，实际 %d", n)
	}
}

// TestMigrateExecutorConcurrentIndexValid CIC 迁移正常执行：索引 valid、版本落库
func TestMigrateExecutorConcurrentIndexValid(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	freshMigrateDB(t, "migrator_cic_ok")
	dsn := migrateTestDSN(t, "migrator_cic_ok")
	files := fstest.MapFS{
		"0001_table.sql": &fstest.MapFile{Data: []byte("CREATE TABLE IF NOT EXISTS cic_t (id INT PRIMARY KEY);")},
		"0002_cic.sql":   &fstest.MapFile{Data: []byte("CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_cic_ok ON cic_t (id);")},
	}

	applied, _, err := database.RunMigrationsFS(files, ".", dsn)
	if err != nil {
		t.Fatalf("CIC 迁移执行失败: %v", err)
	}
	if applied != 2 {
		t.Fatalf("应应用 2 个迁移，实际 %d", applied)
	}

	db := connectMigrateDB(t, dsn)
	defer db.Close()
	var valid bool
	if err := db.QueryRow("SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE c.relname='idx_cic_ok'").Scan(&valid); err != nil {
		t.Fatalf("查询索引有效性失败: %v", err)
	}
	if !valid {
		t.Fatal("正常 CIC 构建的索引应 indisvalid=true")
	}
	if n := countMigrations(t, db, "SELECT COUNT(*) FROM schema_migrations WHERE version=2"); n != 1 {
		t.Fatal("校验通过后版本应落库")
	}
}

// TestMigrateExecutorConcurrentIndexInvalid 预置 INVALID 残留索引（模拟 CIC 被中断）：
// IF NOT EXISTS 重放"成功"但校验拦截——报错提示 DROP、版本不落库；DROP 后重放自愈
func TestMigrateExecutorConcurrentIndexInvalid(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	freshMigrateDB(t, "migrator_cic_bad")
	dsn := migrateTestDSN(t, "migrator_cic_bad")
	cic := fstest.MapFS{
		"0001_cic.sql": &fstest.MapFile{Data: []byte("CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_cic_bad ON cic_t (id);")},
	}

	db := connectMigrateDB(t, dsn)
	defer db.Close()
	// 场景铺垫：表已建、同名 INVALID 索引已存在（CIC 中断残留），版本表为空
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS cic_t (id INT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE INDEX idx_cic_bad ON cic_t (id)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'idx_cic_bad'::regclass"); err != nil {
		t.Fatalf("预置 INVALID 索引失败（需库 owner 权限）: %v", err)
	}

	applied, _, err := database.RunMigrationsFS(cic, ".", dsn)
	if err == nil {
		t.Fatal("INVALID 残留索引应拦截迁移，实际重放成功")
	}
	if !strings.Contains(err.Error(), "DROP INDEX IF EXISTS idx_cic_bad") {
		t.Fatalf("错误信息应给出修复动作，实际: %v", err)
	}
	if applied != 0 {
		t.Fatalf("校验失败版本不得落库，实际 applied=%d", applied)
	}
	if n := countMigrations(t, db, "SELECT COUNT(*) FROM schema_migrations"); n != 0 {
		t.Fatal("校验失败版本不得记录（记录即永久跳过修复）")
	}

	// 修复（DROP 残留）后重放成功：自愈路径闭环
	if _, err := db.Exec("DROP INDEX IF EXISTS idx_cic_bad"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := database.RunMigrationsFS(cic, ".", dsn); err != nil {
		t.Fatalf("DROP 残留后重放应成功: %v", err)
	}
	if n := countMigrations(t, db, "SELECT COUNT(*) FROM schema_migrations"); n != 1 {
		t.Fatalf("重放后版本表应有 1 行，实际 %d", n)
	}
}

// connectMigrateDB 直连迁移目标库（独立于 freshMigrateDB 的连接生命周期）
func connectMigrateDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return stdlib.OpenDB(*cc)
}

// TestMigrateExecutorConcurrent 双执行器并发跑同一库：advisory lock 串行化，
// 两边都成功且应用集恰好互补（合计等于全量，无重复应用）
func TestMigrateExecutorConcurrent(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	freshMigrateDB(t, "migrator_c")
	dsn := migrateTestDSN(t, "migrator_c")

	type result struct {
		applied, skipped int
		err              error
	}
	done := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			a, s, err := database.RunMigrationsFS(migrations.FS, ".", dsn)
			done <- result{a, s, err}
		}()
	}
	total := 0
	var errs []error
	for i := 0; i < 2; i++ {
		select {
		case r := <-done:
			if r.err != nil {
				errs = append(errs, r.err)
			}
			total += r.applied
		case <-time.After(5 * time.Minute):
			t.Fatal("并发执行超时")
		}
	}
	if len(errs) > 0 {
		for _, err := range errs {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) {
				t.Errorf("并发执行失败: %v | detail=%s", err, pgErr.Detail)
			} else {
				t.Errorf("并发执行失败: %v", err)
			}
		}
		t.FailNow()
	}
	if total != appliedTotal(t, dsn) {
		t.Fatalf("两次 applied 合计 %d 应等于版本表全量", total)
	}
}

// appliedTotal 并发用例的基准：版本表实际行数
func appliedTotal(t *testing.T, dsn string) int {
	t.Helper()
	cc, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cc)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
