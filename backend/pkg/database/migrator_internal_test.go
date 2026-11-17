package database

import (
	"testing"
	"testing/fstest"
)

func TestLoadMigrations(t *testing.T) {
	fsys := fstest.MapFS{
		"0002_b.sql":    &fstest.MapFile{Data: []byte("SELECT 2;")},
		"0001_a.sql":    &fstest.MapFile{Data: []byte("SELECT 1;")},
		"0010_j.sql":    &fstest.MapFile{Data: []byte("-- CONCURRENTLY 不能进事务\nCREATE INDEX CONCURRENTLY i ON t (c);")},
		"notes.txt":     &fstest.MapFile{Data: []byte("非 SQL 文件应拒绝")},
		"sub/0011.sql":  &fstest.MapFile{Data: []byte("SELECT 11;")},
		"0003_conf.sql": &fstest.MapFile{Data: []byte("SELECT 3;")},
		"0003_dup.sql":  &fstest.MapFile{Data: []byte("SELECT 3 dup;")},
	}

	// 规范子集：版本号升序 + CONCURRENTLY 文件识别
	sub := fstest.MapFS{
		"0002_b.sql":   fsys["0002_b.sql"],
		"0001_a.sql":   fsys["0001_a.sql"],
		"0010_j.sql":   fsys["0010_j.sql"],
		"sub/0011.sql": fsys["sub/0011.sql"],
	}
	list, err := loadMigrations(sub, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("应加载 3 个迁移，实际 %d", len(list))
	}
	if list[0].version != 1 || list[1].version != 2 || list[2].version != 10 {
		t.Fatalf("应按版本号升序: %v", list)
	}
	if !concurrentIndexRe.Match(list[2].body) {
		t.Fatal("0010 应识别为 CONCURRENTLY 非事务路径")
	}
	if concurrentIndexRe.Match(list[1].body) {
		t.Fatal("普通文件不应走非事务路径")
	}

	// 文件名不规范必须报错（静默跳过会让新迁移永远不被执行）
	if _, err := loadMigrations(fsys, "."); err == nil {
		t.Fatal("含非规范文件名时应报错")
	}

	dup := fstest.MapFS{
		"0003_conf.sql": fsys["0003_conf.sql"],
		"0003_dup.sql":  fsys["0003_dup.sql"],
	}
	if _, err := loadMigrations(dup, "."); err == nil {
		t.Fatal("版本号重复应报错")
	}

	if _, err := loadMigrations(fstest.MapFS{}, "."); err == nil {
		t.Fatal("空迁移集应报错而非静默成功")
	}
}

func TestConcurrentIndexName(t *testing.T) {
	cases := []struct {
		name string
		stmt string
		want string
	}{
		{"裸名 CIC IF NOT EXISTS", "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_a ON t (c);", "idx_a"},
		{"裸名 CIC 无 IF NOT EXISTS", "CREATE INDEX CONCURRENTLY idx_b ON t (c);", "idx_b"},
		{"UNIQUE CIC", "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uk_c ON t (c);", "uk_c"},
		{"双引号引用名", `CREATE INDEX CONCURRENTLY IF NOT EXISTS "idx d" ON t (c);`, "idx d"},
		{"方括号引用名", "CREATE INDEX CONCURRENTLY IF NOT EXISTS [idx e] ON t (c);", "idx e"},
		{"前导注释与换行", "-- 注释\nCREATE INDEX CONCURRENTLY IF NOT EXISTS idx_f\n  ON t (c)", "idx_f"},
		{"普通 CREATE INDEX 不匹配", "CREATE INDEX idx_g ON t (c);", ""},
		{"DROP INDEX 不匹配", "DROP INDEX IF EXISTS idx_h;", ""},
		{"非索引语句含 CONCURRENTLY 字样不匹配", "-- CONCURRENTLY 不锁写\nSELECT 1;", ""},
		{"真实迁移文件形态（0045 拆片段）", "-- Phase: 索引补充\n-- CONCURRENTLY 不锁写\nCREATE INDEX CONCURRENTLY IF NOT EXISTS idx_platform_events_status_created\n    ON platform_events (status, created_at)", "idx_platform_events_status_created"},
	}
	for _, c := range cases {
		if got := concurrentIndexName(c.stmt); got != c.want {
			t.Errorf("%s: concurrentIndexName = %q, want %q", c.name, got, c.want)
		}
	}
}
