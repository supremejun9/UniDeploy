package integration

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/migrations"
	"github.com/unideploy/unideploy/pkg/database"
)

// TestMigrationDrift schema 漂移门禁：
// 独立数据库 drift_a 执行 migrations/*.sql（生产 DB_AUTO_MIGRATE=false 路径），
// 独立数据库 drift_b 执行 AutoMigrate（仅测试建库路径），
// 以 AutoMigrate 产物为基准逐表比对列集合，任何漂移都会让测试（与 CI）失败。
func TestMigrationDrift(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}

	openFresh := func(name string) *gorm.DB {
		t.Helper()
		db, err := gorm.Open(postgres.New(postgres.Config{Conn: freshMigrateDB(t, name)}), &gorm.Config{
			Logger: gormlogger.Default.LogMode(gormlogger.Silent),
		})
		if err != nil {
			t.Fatal(err)
		}
		return db
	}

	dbA := openFresh("drift_a")
	if _, _, err := database.RunMigrationsFS(migrations.FS, ".", migrateTestDSN(t, "drift_a")); err != nil {
		t.Fatalf("迁移执行器执行 migrations 失败: %v", err)
	}

	dbB := openFresh("drift_b")
	if err := database.AutoMigrate(dbB); err != nil {
		t.Fatalf("AutoMigrate 失败: %v", err)
	}

	columns := func(db *gorm.DB) (map[string]map[string]bool, error) {
		var rows []struct {
			TableName  string `gorm:"column:table_name"`
			ColumnName string `gorm:"column:column_name"`
		}
		// 排除迁移执行器的版本表：它属于执行器而非业务 schema，
		// AutoMigrate 侧不产出该表，参与比对必然误报漂移
		err := db.Raw(`SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = 'public' AND table_name <> 'schema_migrations'`).Scan(&rows).Error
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
		if err := db.Raw(`SELECT indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename <> 'schema_migrations'`).Scan(&rows).Error; err != nil {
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
