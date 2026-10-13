package integration

import (
	"fmt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/unideploy/unideploy/pkg/database"
)

// TestMigrationDrift schema 漂移门禁：
// 独立数据库 drift_a 执行 migrations/*.sql（生产 DB_AUTO_MIGRATE=false 路径），
// 独立数据库 drift_b 执行 AutoMigrate（开发/测试路径），
// 以 AutoMigrate 产物为基准逐表比对列集合，任何漂移都会让测试（与 CI）失败。
func TestMigrationDrift(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}

	baseDSN := os.Getenv("TEST_DB_URL")
	if baseDSN == "" {
		baseDSN = "host=127.0.0.1 port=5432 user=unideploy password=unideploy dbname=test_db sslmode=disable TimeZone=UTC"
	}

	withDBName := func(dsn, name string) string {
		return strings.Replace(dsn, "dbname=test_db", "dbname="+name, 1)
	}

	openFresh := func(name string) (*gorm.DB, func(), error) {
		// 管理操作（DROP/CREATE DATABASE）复用 TestMain 已建立的连接：
		// 本机 docker 端口代理对空闲后的新建连接偶发返回瞬时认证失败（28P01），
		// 活跃连接不受影响；新建库连接再以有限重试兜底
		dropCreate := func() error {
			if err := testDB.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)").Error; err != nil {
				return err
			}
			return testDB.Exec("CREATE DATABASE " + name).Error
		}
		var err error
		for attempt := 1; attempt <= 3; attempt++ {
			if err = dropCreate(); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("创建 %s 失败: %w", name, err)
		}
		var db *gorm.DB
		for attempt := 1; attempt <= 3; attempt++ {
			db, err = gorm.Open(postgres.Open(withDBName(baseDSN, name)), &gorm.Config{
				Logger: gormlogger.Default.LogMode(gormlogger.Silent),
			})
			if err == nil {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil {
			return nil, nil, err
		}
		cleanup := func() {
			if sqlDB, err := db.DB(); err == nil {
				_ = sqlDB.Close()
			}
			_ = testDB.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)").Error
		}
		return db, cleanup, nil
	}

	// ---- drift_a：SQL 迁移 ----
	dbA, cleanupA, err := openFresh("drift_a")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupA()

	migrations, err := filepath.Glob("../../migrations/*.sql")
	if err != nil || len(migrations) == 0 {
		t.Fatalf("读取迁移脚本失败: %v", err)
	}
	sort.Strings(migrations)
	for _, m := range migrations {
		buf, err := os.ReadFile(m)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", m, err)
		}
		// 逐语句执行：CREATE INDEX CONCURRENTLY 不能在事务块内运行，
		// 而 lib/pq 对单次 Exec 的多语句脚本按隐式事务处理
		for _, stmt := range strings.Split(string(buf), ";") {
			trimmed := strings.TrimSpace(stmt)
			if trimmed == "" {
				continue
			}
			if err := dbA.Exec(trimmed).Error; err != nil {
				t.Fatalf("执行 %s 失败: %v", m, err)
			}
		}
	}

	// ---- drift_b：AutoMigrate ----
	dbB, cleanupB, err := openFresh("drift_b")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupB()
	if err := database.AutoMigrate(dbB); err != nil {
		t.Fatalf("AutoMigrate 失败: %v", err)
	}

	columns := func(db *gorm.DB) (map[string]map[string]bool, error) {
		var rows []struct {
			TableName  string `gorm:"column:table_name"`
			ColumnName string `gorm:"column:column_name"`
		}
		err := db.Raw(`SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = 'public'`).Scan(&rows).Error
		if err != nil {
			return nil, err
		}
		out := map[string]map[string]bool{}
		for _, r := range rows {
			if out[r.TableName] == nil {
				out[r.TableName] = map[string]bool{}
			}
			out[r.TableName][r.ColumnName] = true
		}
		return out, nil
	}

	colsA, err := columns(dbA)
	if err != nil {
		t.Fatal(err)
	}
	colsB, err := columns(dbB)
	if err != nil {
		t.Fatal(err)
	}

	var problems []string
	for table, bCols := range colsB {
		aCols, ok := colsA[table]
		if !ok {
			problems = append(problems, fmt.Sprintf("表 %s：AutoMigrate 产物存在但 migrations 缺表", table))
			continue
		}
		for col := range bCols {
			if !aCols[col] {
				problems = append(problems, fmt.Sprintf("表 %s：migrations 缺列 %s（模型已有）", table, col))
			}
		}
		for col := range aCols {
			if !bCols[col] {
				problems = append(problems, fmt.Sprintf("表 %s：migrations 多列 %s（模型无，确认是否为历史遗留）", table, col))
			}
		}
	}

	if len(problems) > 0 {
		t.Fatalf("检测到迁移与模型 schema 漂移（%d 处）：\n%s", len(problems), strings.Join(problems, "\n"))
	}

	// ---- 唯一约束对齐（F-13）：SQL 迁移 vs AutoMigrate 的唯一索引集合 ----
	// 列集合一致不代表约束一致：迁移侧残留的全局唯一列约束、缺失的部分唯一索引
	// （WHERE deleted_at IS NULL）都会让同一份数据在两条路径下表现出不同的唯一性
	// 语义。按「表 + 列集合 + WHERE 谓词」归一化比对，索引名差异不视为漂移。
	uniqueKeys := func(db *gorm.DB) (map[string]string, error) {
		var rows []struct {
			IndexDef string `gorm:"column:indexdef"`
		}
		if err := db.Raw(`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public'`).Scan(&rows).Error; err != nil {
			return nil, err
		}
		norm := func(s string) string {
			s = strings.ToLower(s)
			for _, ch := range []string{" ", "'", `"`, "(", ")", "`"} {
				s = strings.ReplaceAll(s, ch, "")
			}
			return s
		}
		out := map[string]string{}
		for _, r := range rows {
			def := r.IndexDef
			if !strings.HasPrefix(def, "CREATE UNIQUE INDEX") {
				continue
			}
			onIdx := strings.Index(def, " ON ")
			if onIdx < 0 {
				continue
			}
			name := def[len("CREATE UNIQUE INDEX"):onIdx]
			rest := def[onIdx+len(" ON "):]
			open := strings.Index(rest, "(")
			close1 := strings.Index(rest, ")")
			if open < 0 || close1 < open {
				continue
			}
			table := strings.TrimSpace(rest[:open])
			if i := strings.Index(table, " "); i >= 0 { // tbl USING btree (...)
				table = table[:i]
			}
			cols := strings.Split(rest[open+1:close1], ",")
			for i := range cols {
				cols[i] = norm(cols[i])
			}
			sort.Strings(cols)
			where := ""
			if w := strings.Index(strings.ToUpper(rest[close1:]), "WHERE"); w >= 0 {
				where = norm(rest[close1+w+len("WHERE"):])
			}
			key := table + "|" + strings.Join(cols, ",") + "|" + where
			out[key] = strings.TrimSpace(name)
		}
		return out, nil
	}

	uniqA, err := uniqueKeys(dbA)
	if err != nil {
		t.Fatal(err)
	}
	uniqB, err := uniqueKeys(dbB)
	if err != nil {
		t.Fatal(err)
	}
	var constraintProblems []string
	for key, nameA := range uniqA {
		if _, ok := uniqB[key]; !ok {
			constraintProblems = append(constraintProblems,
				fmt.Sprintf("唯一约束仅在 migrations 存在（%s），AutoMigrate 缺失", describeUnique(key, nameA)))
		}
	}
	for key, nameB := range uniqB {
		if _, ok := uniqA[key]; !ok {
			constraintProblems = append(constraintProblems,
				fmt.Sprintf("唯一约束仅在 AutoMigrate 存在（%s），migrations 缺失", describeUnique(key, nameB)))
		}
	}
	if len(constraintProblems) > 0 {
		t.Fatalf("检测到迁移与模型唯一约束漂移（%d 处）：\n%s",
			len(constraintProblems), strings.Join(constraintProblems, "\n"))
	}
}

// describeUnique 生成漂移报告的可读描述：表(列…) WHERE 谓词 [索引名]
func describeUnique(key, indexName string) string {
	parts := strings.SplitN(key, "|", 3)
	where := ""
	if parts[2] != "" {
		where = " WHERE " + parts[2]
	}
	return fmt.Sprintf("%s(%s)%s [%s]", parts[0], parts[1], where, indexName)
}
