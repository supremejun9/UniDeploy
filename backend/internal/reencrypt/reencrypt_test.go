package reencrypt

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/testdb"
	"github.com/unideploy/unideploy/pkg/crypto"
)

const (
	reencryptOldKey = "0123456789abcdef0123456789abcdef"
	reencryptNewKey = "fedcba9876543210fedcba9876543210"
)

func reencryptTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	cfg, err := pgx.ParseConfig(testdb.BaseDSN())
	if err != nil {
		t.Fatal("轮换测试 DSN 格式无效")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	base := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = base.Close() })
	if err := base.PingContext(ctx); err != nil {
		t.Skipf("Postgres 测试库不可达，跳过: %v", err)
	}
	// Run 全量扫表，必须连接各测试自己的库，不能在共享库留下密文。
	tmpName := "reencrypt_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := base.ExecContext(ctx, "CREATE DATABASE "+tmpName); err != nil {
		t.Fatalf("创建临时库失败: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := base.ExecContext(ctx, "DROP DATABASE "+tmpName); err != nil {
			t.Errorf("删除本用例的临时库失败: %v", err)
		}
	})
	cfg.Database = tmpName
	sqlDB := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	if err != nil {
		t.Fatalf("连接临时库失败: %v", err)
	}
	// Run 全量扫六表：任一表缺失即读取失败，AutoMigrate 全部覆盖模型
	if err := db.AutoMigrate(
		&model.Environment{}, &model.RegistryCredential{}, &model.SystemSetting{},
		&model.PipelineNode{}, &model.PipelineRunNode{}, &model.BuildCredential{},
	); err != nil {
		t.Fatalf("迁移轮换覆盖表失败: %v", err)
	}
	return db
}

// 场景：build_credentials.secret 用旧密钥密文落库，轮换后必须可用新密钥解密
func TestRunRotatesBuildCredentials(t *testing.T) {
	db := reencryptTestDB(t)
	plain := "<server>\n  <password>top-secret-maven-token</password>\n</server>"

	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	cred := &model.BuildCredential{Name: "rot-test-maven", Type: model.BuildCredentialTypeMavenSettings, Secret: plain}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("种子凭证写入失败: %v", err)
	}

	n, err := Run(db, reencryptOldKey, reencryptNewKey, false)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if n < 1 {
		t.Fatalf("processed = %d, want >= 1", n)
	}

	var raw struct{ Secret string }
	if err := db.Table("build_credentials").Select("secret").Where("id = ?", cred.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读回密文失败: %v", err)
	}
	if !crypto.IsEncrypted(raw.Secret) {
		t.Fatalf("轮换后 secret 非密文形态: %q", raw.Secret)
	}
	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	got, err := crypto.Decrypt(raw.Secret)
	if err != nil {
		t.Fatalf("新密钥解密失败（轮换未覆盖 build_credentials）: %v", err)
	}
	if got != plain {
		t.Errorf("解密内容不匹配: got %q want %q", got, plain)
	}
}

// 轮换覆盖自检：加密字段注册表必须包含 build_credentials（新增加密字段须同步登记）
func TestCoveredColumnsIncludeBuildCredentials(t *testing.T) {
	covered := CoveredColumns()
	cols, ok := covered["build_credentials"]
	if !ok {
		t.Fatal("CoveredColumns 未登记 build_credentials（轮换盲区）")
	}
	found := false
	for _, c := range cols {
		if c == "secret" {
			found = true
		}
	}
	if !found {
		t.Errorf("build_credentials 覆盖列 = %v, want 含 secret", cols)
	}
}

// 失败恢复（19a）：旧密钥错误时全量中止，库保持原状——原密文仍可用真实旧密钥解开
func TestWrongOldKeyLeavesDataIntact(t *testing.T) {
	db := reencryptTestDB(t)
	plain := "kubeconfig-content-keep-me"
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	cred := &model.RegistryCredential{Name: "rot-intact", Type: "harbor", RegistryURL: "https://harbor.example.com", Username: "u", Secret: plain}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("种子凭证写入失败: %v", err)
	}

	if _, err := Run(db, "ffffffffffffffffffffffffffffffff", reencryptNewKey, false); err == nil {
		t.Fatal("错误旧密钥应失败")
	}

	var raw struct{ Secret string }
	if err := db.Table("registry_credentials").Select("secret").Where("id = ?", cred.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读回密文失败: %v", err)
	}
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	got, err := crypto.Decrypt(raw.Secret)
	if err != nil {
		t.Fatalf("失败回滚后原密文应仍可用旧密钥解密: %v", err)
	}
	if got != plain {
		t.Errorf("明文不匹配: got %q want %q", got, plain)
	}
}

// 失败恢复（19a）：已轮换后误用旧密钥重跑——必须失败且新密文保持可用新密钥解密；
// 恢复动作是「继续使用新密钥」，而不是再次轮换
func TestRerunAfterRotationFailsWithoutCorruption(t *testing.T) {
	db := reencryptTestDB(t)
	plain := "post-rotation-secret"
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	cred := &model.BuildCredential{Name: "rot-rerun", Type: model.BuildCredentialTypeNpmrc, Secret: plain}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("种子凭证写入失败: %v", err)
	}
	if _, err := Run(db, reencryptOldKey, reencryptNewKey, false); err != nil {
		t.Fatalf("首次轮换失败: %v", err)
	}

	if _, err := Run(db, reencryptOldKey, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", false); err == nil {
		t.Fatal("旧密钥已失效，重跑必须失败")
	}

	var raw struct{ Secret string }
	if err := db.Table("build_credentials").Select("secret").Where("id = ?", cred.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读回密文失败: %v", err)
	}
	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	got, err := crypto.Decrypt(raw.Secret)
	if err != nil || got != plain {
		t.Fatalf("重跑失败不得损坏已轮换密文: got %q err=%v", got, err)
	}
}

// dry-run 不写库：通过校验但原密文仍只能用旧密钥解开
func TestDryRunDoesNotWrite(t *testing.T) {
	db := reencryptTestDB(t)
	plain := "dry-run-secret"
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	cred := &model.BuildCredential{Name: "rot-dry", Type: model.BuildCredentialTypeNpmrc, Secret: plain}
	if err := db.Create(cred).Error; err != nil {
		t.Fatalf("种子凭证写入失败: %v", err)
	}
	if _, err := Run(db, reencryptOldKey, reencryptNewKey, true); err != nil {
		t.Fatalf("dry-run 应通过: %v", err)
	}
	var raw struct{ Secret string }
	if err := db.Table("build_credentials").Select("secret").Where("id = ?", cred.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读回密文失败: %v", err)
	}
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	if got, err := crypto.Decrypt(raw.Secret); err != nil || got != plain {
		t.Fatalf("dry-run 不得写库: got %q err=%v", got, err)
	}
}
