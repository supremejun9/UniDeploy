package testdb_test

import (
	"testing"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/testdb"
)

type probe struct {
	ID   uint `gorm:"primaryKey"`
	Name string
}

// 两个 schema 建同名表后数据互不可见；同 schema 二次 Open 复用连接保留数据
func TestOpenIsolatesSchemas(t *testing.T) {
	migrate := func(db *gorm.DB) error { return db.AutoMigrate(&probe{}) }

	first, err := testdb.Open("ut_testdb_probe_a", migrate)
	if err != nil {
		if testdb.IsMigrateError(err) {
			t.Fatal(err)
		}
		t.Skipf("Postgres 测试库不可用，跳过（TEST_DB_URL）: %v", err)
	}
	second, err := testdb.Open("ut_testdb_probe_b", migrate)
	if err != nil {
		t.Fatalf("打开第二个隔离 schema 失败: %v", err)
	}

	if err := first.Create(&probe{Name: "only-in-a"}).Error; err != nil {
		t.Fatalf("写入 schema A 失败: %v", err)
	}
	var leaked int64
	if err := second.Model(&probe{}).Where("name = ?", "only-in-a").Count(&leaked).Error; err != nil {
		t.Fatalf("查询 schema B 失败: %v", err)
	}
	if leaked != 0 {
		t.Fatalf("schema 隔离失效：schema B 看到了 schema A 的数据（%d 行）", leaked)
	}

	again, err := testdb.Open("ut_testdb_probe_a", nil)
	if err != nil {
		t.Fatalf("重复打开 schema A 失败: %v", err)
	}
	var kept int64
	if err := again.Model(&probe{}).Where("name = ?", "only-in-a").Count(&kept).Error; err != nil {
		t.Fatalf("复开 schema A 查询失败: %v", err)
	}
	if kept != 1 {
		t.Fatalf("同进程重复 Open 应复用 schema，期望 1 行，实际 %d 行", kept)
	}
}

func TestOpenRejectsIllegalSchemaName(t *testing.T) {
	if _, err := testdb.Open("Bad-Name", nil); err == nil {
		t.Fatal("非法 schema 名应被拒绝")
	}
	if _, err := testdb.Open("", nil); err == nil {
		t.Fatal("空 schema 名应被拒绝")
	}
}
