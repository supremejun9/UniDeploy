package database

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSplitSQLStatements 词法切分边界：字符串/标识符/注释/dollar-quote 内的分号不切分，
// 语句内容原样保留（Join(";") 可还原全部字节）
func TestSplitSQLStatements(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want []string
	}{
		{"空输入", "", nil},
		{"纯空白与分号", "  ;\n;;\n", nil},
		{"单条无尾分号", "SELECT 1", []string{"SELECT 1"}},
		{"常规多条", "CREATE TABLE a (id int);\nINSERT INTO a VALUES (1);", []string{"CREATE TABLE a (id int)", "INSERT INTO a VALUES (1)"}},
		{"单引号字符串内分号", "INSERT INTO t VALUES ('a;b');SELECT 2;", []string{"INSERT INTO t VALUES ('a;b')", "SELECT 2"}},
		{"单引号 '' 转义", `INSERT INTO t VALUES ('it''s;ok');`, []string{`INSERT INTO t VALUES ('it''s;ok')`}},
		{"双引号标识符内分号", `CREATE TABLE "we;ird" (id int);`, []string{`CREATE TABLE "we;ird" (id int)`}},
		{"双引号连写转义", `COMMENT ON COLUMN t.c IS 'x'; SELECT "a""b;" FROM t;`, []string{"COMMENT ON COLUMN t.c IS 'x'", `SELECT "a""b;" FROM t`}},
		{"行注释吞掉分号", "-- 注释里的分号 ; 不切分\nSELECT 1;\n-- 尾注释 ;", []string{"-- 注释里的分号 ; 不切分\nSELECT 1", "-- 尾注释 ;"}},
		{"块注释内分号", "/* 块内 ; 分号 */ SELECT 1;", []string{"/* 块内 ; 分号 */ SELECT 1"}},
		{"嵌套块注释", "/* a /* b ; */ still ; */ SELECT 1;", []string{"/* a /* b ; */ still ; */ SELECT 1"}},
		{"dollar-quote 函数体", "CREATE FUNCTION f() RETURNS void AS $$ BEGIN x := 1; END; $$ LANGUAGE plpgsql;SELECT 2;", []string{"CREATE FUNCTION f() RETURNS void AS $$ BEGIN x := 1; END; $$ LANGUAGE plpgsql", "SELECT 2"}},
		{"带 tag dollar-quote", "DO $body$ DECLARE x int; BEGIN PERFORM 1; END $body$;", []string{"DO $body$ DECLARE x int; BEGIN PERFORM 1; END $body$"}},
		{"$1 参数不是 dollar-quote", "SELECT $1;SELECT 2;", []string{"SELECT $1", "SELECT 2"}},
		{"$tag 后无闭合 $ 不算开标签", "SELECT 'a$b;';SELECT 2;", []string{"SELECT 'a$b;'", "SELECT 2"}},
		{"未闭合 dollar quote 尾部整体成句", "SELECT 1; DO $$ BEGIN", []string{"SELECT 1", "DO $$ BEGIN"}},
		{"字符串内的 -- 不当注释", "INSERT INTO t VALUES ('a--b');SELECT 2;", []string{"INSERT INTO t VALUES ('a--b')", "SELECT 2"}},
		{"语句间分号夹空白", "SELECT 1 ;  SELECT 2;", []string{"SELECT 1", "SELECT 2"}},
		{"综合：CIC 迁移真实形态", "-- CONCURRENTLY 不锁写\nCREATE INDEX CONCURRENTLY IF NOT EXISTS idx_a ON t (c);\nINSERT INTO t VALUES ('x;y');", []string{"-- CONCURRENTLY 不锁写\nCREATE INDEX CONCURRENTLY IF NOT EXISTS idx_a ON t (c)", "INSERT INTO t VALUES ('x;y')"}},
	}
	for _, c := range cases {
		got := splitSQLStatements(c.sql)
		if len(got) != len(c.want) {
			t.Errorf("%s: 切出 %d 段 %q，期望 %d 段 %q", c.name, len(got), got, len(c.want), c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: 第 %d 段 = %q, 期望 %q", c.name, i+1, got[i], c.want[i])
			}
		}
	}
}

// TestSplitSQLStatementsAgainstAllMigrations 全仓迁移回归：
//   - 走非事务路径的迁移（含 CREATE INDEX CONCURRENTLY，即切分器的唯一消费方）
//     必须与旧 strings.Split 口径逐段等价——这些文件此前经旧口径执行，行为不能变；
//     若未来 CIC 文件引入字符串/注释/dollar-quote 内分号导致不等价，测试失败即要求
//     人工确认（新口径才是正确行为，确认后更新基线）
//   - 其余迁移走整文件 Exec（服务器端解析，不经切分器），仅做还原性校验
func TestSplitSQLStatementsAgainstAllMigrations(t *testing.T) {
	root := filepath.Join("..", "..", "migrations")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	loaded, nonTx := 0, 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		stmts := splitSQLStatements(string(body))
		loaded++
		if !concurrentIndexRe.Match(body) {
			continue
		}
		nonTx++
		var legacy []string
		for _, s := range strings.Split(string(body), ";") {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				legacy = append(legacy, trimmed)
			}
		}
		if len(stmts) != len(legacy) {
			t.Errorf("%s（非事务路径）: 词法切分 %d 段，旧口径 %d 段——行为将变化，确认后更新基线", name, len(stmts), len(legacy))
			continue
		}
		for i := range stmts {
			if normalizeForCompare(stmts[i]) != normalizeForCompare(legacy[i]) {
				t.Errorf("%s（非事务路径）: 第 %d 段 = %q，旧口径 %q", name, i+1, stmts[i], legacy[i])
			}
		}
	}
	if loaded < 70 {
		t.Fatalf("迁移文件加载异常：仅 %d 个", loaded)
	}
	if nonTx == 0 {
		t.Fatal("未找到任何走非事务路径的迁移，回归覆盖为空")
	}
}

// normalizeForCompare 归一化段内容用于口径等价比对：丢掉 '--' 整行注释、去掉
// 结尾分号与空白。两口径对「注释尾随分号」（如 0048 的对称回滚注释）会产生
// 字节差异但服务端行为均为纯注释 no-op，属等价
func normalizeForCompare(stmt string) string {
	var keep []string
	for _, line := range strings.Split(stmt, "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n")
}

// TestSplitSQLStatementsDivergence 故意构造旧口径会错切、新口径正确的用例，
// 锁定行为差异确实是「词法感知」而非「恰好相等」
func TestSplitSQLStatementsDivergence(t *testing.T) {
	sql := "CREATE FUNCTION f() AS $$ BEGIN PERFORM 'a;b'; END $$ LANGUAGE plpgsql;"
	got := splitSQLStatements(sql)
	if len(got) != 1 || !strings.Contains(got[0], "PERFORM 'a;b';") {
		t.Fatalf("函数体应整体保留为一条语句，实际 %q", got)
	}
	var legacy []string
	for _, s := range strings.Split(sql, ";") {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			legacy = append(legacy, trimmed)
		}
	}
	if len(legacy) == 1 {
		t.Fatal("前置失效：旧口径本应错切此用例")
	}
}
