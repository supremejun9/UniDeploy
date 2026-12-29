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
	// Run 全量扫九表：任一表缺失即读取失败，AutoMigrate 全部覆盖模型
	if err := db.AutoMigrate(
		&model.Environment{}, &model.RegistryCredential{}, &model.SystemSetting{},
		&model.PipelineNode{}, &model.PipelineRunNode{}, &model.BuildCredential{},
		&model.DeployHost{}, &model.GitLabRepo{}, &model.ApplicationSecret{},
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

// 场景：deploy_hosts.password 与 private_key 用旧密钥密文落库，轮换后必须可用新密钥解密
func TestRunRotatesDeployHosts(t *testing.T) {
	db := reencryptTestDB(t)
	plainPass := "ssh-s3cr3t-pass!"
	plainKey := "-----BEGIN OPENSSH PRIVATE KEY-----\ntest-key-body\n-----END OPENSSH PRIVATE KEY-----"

	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	host := &model.DeployHost{
		Name:       "rot-test-host",
		Host:       "10.0.0.88",
		Port:       22,
		Username:   "deploy",
		AuthType:   model.SSHAuthTypePassword,
		Password:   plainPass,
		PrivateKey: plainKey,
	}
	if err := db.Create(host).Error; err != nil {
		t.Fatalf("种子部署主机写入失败: %v", err)
	}

	n, err := Run(db, reencryptOldKey, reencryptNewKey, false)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if n < 1 {
		t.Fatalf("processed = %d, want >= 1", n)
	}

	var raw struct {
		Password   string `gorm:"column:password"`
		PrivateKey string `gorm:"column:private_key"`
	}
	if err := db.Table("deploy_hosts").Select("password", "private_key").Where("id = ?", host.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读回 deploy_hosts 密文失败: %v", err)
	}
	if !crypto.IsEncrypted(raw.Password) || !crypto.IsEncrypted(raw.PrivateKey) {
		t.Fatalf("轮换后 deploy_hosts 凭据应为密文形态: pass=%q key=%q", raw.Password, raw.PrivateKey)
	}
	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	gotPass, err := crypto.Decrypt(raw.Password)
	if err != nil || gotPass != plainPass {
		t.Fatalf("password 新密钥解密不匹配: got=%q err=%v", gotPass, err)
	}
	gotKey, err := crypto.Decrypt(raw.PrivateKey)
	if err != nil || gotKey != plainKey {
		t.Fatalf("private_key 新密钥解密不匹配: got=%q err=%v", gotKey, err)
	}
}

func TestCoveredColumnsIncludeDeployHosts(t *testing.T) {
	covered := CoveredColumns()
	cols, ok := covered["deploy_hosts"]
	if !ok {
		t.Fatal("CoveredColumns 未登记 deploy_hosts（轮换盲区）")
	}
	want := map[string]bool{"password": false, "private_key": false}
	for _, c := range cols {
		if _, exists := want[c]; exists {
			want[c] = true
		}
	}
	for col, found := range want {
		if !found {
			t.Errorf("deploy_hosts 覆盖列 = %v, 缺少 %s", cols, col)
		}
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

// 缺参守卫：密钥空白直接报错，不触库（db 为 nil 也不得 panic）
func TestMissingKeysRejected(t *testing.T) {
	if _, err := Run(nil, "  ", reencryptNewKey, false); err == nil {
		t.Fatal("空旧密钥应报错")
	}
	if _, err := Run(nil, reencryptOldKey, "", false); err == nil {
		t.Fatal("空新密钥应报错")
	}
}

// environments 两加密列轮换 + 历史明文行由新密钥补加密（decryptField 明文透传语义）
func TestRunRotatesEnvironmentsAndUpgradesPlaintext(t *testing.T) {
	db := reencryptTestDB(t)
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	kubeconfig := "apiVersion: v1\nclusters:\n- cluster: {server: https://k8s.example}"
	token := "argocd-jwt-token"
	env := &model.Environment{
		Name: "rot-env-" + uuid.NewString()[:8], K8sClusterURL: "https://k8s.example",
		K8sKubeconfig: kubeconfig, ArgoCDURL: "https://argocd.example", ArgoCDToken: token,
		RegistryURL: "https://harbor.example.com",
	}
	if err := db.Create(env).Error; err != nil {
		t.Fatalf("种子环境写入失败: %v", err)
	}
	// 历史明文行（模型钩子前落库的形态）：轮换时必须被新密钥补加密
	now := time.Now()
	plainRow := map[string]any{
		"id": uuid.NewString(), "name": "rot-env-plain-" + uuid.NewString()[:8],
		"k8s_cluster_url": "https://k8s.example", "k8s_kubeconfig": "legacy-plain-kubeconfig",
		"argocd_url": "https://argocd.example", "argocd_token": "legacy-plain-token",
		"registry_url": "https://harbor.example.com", "created_at": now, "updated_at": now,
	}
	if err := db.Table("environments").Create(plainRow).Error; err != nil {
		t.Fatalf("明文历史行写入失败: %v", err)
	}

	n, err := Run(db, reencryptOldKey, reencryptNewKey, false)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if n < 2 {
		t.Fatalf("processed = %d, want >= 2（两行环境）", n)
	}

	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	var rotated []struct {
		ID            string
		K8sKubeconfig string `gorm:"column:k8s_kubeconfig"`
		ArgoCDToken   string `gorm:"column:argocd_token"`
	}
	if err := db.Table("environments").Select("id", "k8s_kubeconfig", "argocd_token").
		Where("id IN ?", []string{env.ID, plainRow["id"].(string)}).Scan(&rotated).Error; err != nil {
		t.Fatalf("读回环境失败: %v", err)
	}
	want := map[string][2]string{
		env.ID:                  {kubeconfig, token},
		plainRow["id"].(string): {"legacy-plain-kubeconfig", "legacy-plain-token"},
	}
	for _, r := range rotated {
		if !crypto.IsEncrypted(r.K8sKubeconfig) || !crypto.IsEncrypted(r.ArgoCDToken) {
			t.Errorf("环境 %s 轮换后应为密文形态", r.ID)
		}
		if gotKube, err := crypto.Decrypt(r.K8sKubeconfig); err != nil || gotKube != want[r.ID][0] {
			t.Errorf("环境 %s kubeconfig 新密钥解密不匹配: got %q err=%v", r.ID, gotKube, err)
		}
		if gotTok, err := crypto.Decrypt(r.ArgoCDToken); err != nil || gotTok != want[r.ID][1] {
			t.Errorf("环境 %s token 新密钥解密不匹配: got %q err=%v", r.ID, gotTok, err)
		}
	}
}

// system_settings JSONB 树：嵌套密文用新密钥重加密，明文字段/数组/标量原样保留
func TestRunRotatesSystemSettingsTree(t *testing.T) {
	db := reencryptTestDB(t)
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	encOld := func(s string) string {
		c, err := crypto.EncryptIfPlain(s)
		if err != nil {
			t.Fatalf("旧密钥加密失败: %v", err)
		}
		return c
	}
	setting := &model.SystemSetting{Key: "rot-json-" + uuid.NewString()[:8], Value: model.JSONValue{
		"ldap":    map[string]any{"url": "ldap://plain.example", "bindPassword": encOld("ldap-bind-secret")},
		"servers": []any{"node-a", encOld("s3-access-key")},
		"limits":  map[string]any{"retries": float64(3)},
	}}
	if err := db.Create(setting).Error; err != nil {
		t.Fatalf("种子设置写入失败: %v", err)
	}

	if _, err := Run(db, reencryptOldKey, reencryptNewKey, false); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	var raw struct {
		Value model.JSONValue `gorm:"column:value"`
	}
	if err := db.Table("system_settings").Select("value").Where("key = ?", setting.Key).Scan(&raw).Error; err != nil {
		t.Fatalf("读回设置失败: %v", err)
	}
	ldap := raw.Value["ldap"].(map[string]any)
	if ldap["url"] != "ldap://plain.example" {
		t.Errorf("明文字段不得被动加密: %v", ldap["url"])
	}
	if got, err := crypto.Decrypt(ldap["bindPassword"].(string)); err != nil || got != "ldap-bind-secret" {
		t.Errorf("嵌套密文应可用新密钥解密: got %q err=%v", got, err)
	}
	servers := raw.Value["servers"].([]any)
	if servers[0] != "node-a" {
		t.Errorf("数组明文元素不得被动加密: %v", servers[0])
	}
	if got, err := crypto.Decrypt(servers[1].(string)); err != nil || got != "s3-access-key" {
		t.Errorf("数组密文元素应可用新密钥解密: got %q err=%v", got, err)
	}
	if raw.Value["limits"].(map[string]any)["retries"] != float64(3) {
		t.Error("数值标量不得被改写")
	}
}

// 纯明文 system_settings（不含任何 enc:v1: 字段）：轮换不得将其明文字符串误加密破坏
func TestRunPreservesPlainOnlySystemSettings(t *testing.T) {
	db := reencryptTestDB(t)
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	setting := &model.SystemSetting{
		Key: "rot-plain-" + uuid.NewString()[:8],
		Value: model.JSONValue{
			"platform_name": "UniDeploy",
			"nested":        map[string]any{"theme": "light"},
		},
	}
	if err := db.Create(setting).Error; err != nil {
		t.Fatalf("写入纯明文设置失败: %v", err)
	}
	if _, err := Run(db, reencryptOldKey, reencryptNewKey, false); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	var raw struct {
		Value model.JSONValue `gorm:"column:value"`
	}
	if err := db.Table("system_settings").Select("value").Where("key = ?", setting.Key).Scan(&raw).Error; err != nil {
		t.Fatalf("读回纯明文设置失败: %v", err)
	}
	if got, _ := raw.Value["platform_name"].(string); got != "UniDeploy" || crypto.IsEncrypted(got) {
		t.Fatalf("纯明文 platform_name 被错误改写/加密: %q", got)
	}
	if nested, _ := raw.Value["nested"].(map[string]any); nested["theme"] != "light" {
		t.Fatalf("纯明文 nested.theme 被错误改写: %v", nested["theme"])
	}
}

// gitlab_repos.token 轮换覆盖：旧密钥加密落库，轮换后必须可用新密钥解密
func TestRunRotatesGitLabRepos(t *testing.T) {
	db := reencryptTestDB(t)
	plainToken := "glpat-reencrypt-test-token"
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	repo := &model.GitLabRepo{
		Name:          "rot-gitlab-" + uuid.NewString()[:8],
		URL:           "https://gitlab.example.com/devops/gitops.git",
		DefaultBranch: "main",
		Token:         plainToken,
	}
	if err := db.Create(repo).Error; err != nil {
		t.Fatalf("写入 gitlab_repo 失败: %v", err)
	}
	if _, err := Run(db, reencryptOldKey, reencryptNewKey, false); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	var raw struct{ Token string }
	if err := db.Table("gitlab_repos").Select("token").Where("id = ?", repo.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读回 gitlab_repos.token 失败: %v", err)
	}
	if !crypto.IsEncrypted(raw.Token) {
		t.Fatalf("轮换后 token 应为密文: %q", raw.Token)
	}
	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	got, err := crypto.Decrypt(raw.Token)
	if err != nil || got != plainToken {
		t.Fatalf("新密钥解密 gitlab_repos.token 失败: got=%q err=%v", got, err)
	}
}

// pipeline_nodes.config 与 pipeline_run_nodes.config_snapshot：仅顶层 password/private_key
// 参与轮换，其余键原样保留
func TestRunRotatesNodeConfigTopLevelSecretsOnly(t *testing.T) {
	db := reencryptTestDB(t)
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	// pipeline_nodes 外键链 application → pipeline → node，逐级种宿主
	if err := db.AutoMigrate(&model.Application{}, &model.Pipeline{}); err != nil {
		t.Fatalf("迁移宿主表失败: %v", err)
	}
	app := &model.Application{Name: "rot-app-" + uuid.NewString()[:8], GitRepo: "https://git.example/demo.git", CreatedBy: "admin"}
	if err := db.Create(app).Error; err != nil {
		t.Fatalf("种子应用写入失败: %v", err)
	}
	pipeline := &model.Pipeline{ApplicationID: app.ID, Provider: model.PipelineProviderDAG}
	if err := db.Create(pipeline).Error; err != nil {
		t.Fatalf("种子流水线写入失败: %v", err)
	}
	node := &model.PipelineNode{
		PipelineID: pipeline.ID, NodeName: "deploy-rot", NodeType: "deploy",
		Config: model.JSONMap{"password": "db-password", "private_key": "", "webhook_url": "https://hook.example/send?key=node-hook", "image": "repo/app:v1"},
	}
	if err := db.Create(node).Error; err != nil {
		t.Fatalf("种子节点写入失败: %v", err)
	}
	run := &model.PipelineRun{PipelineID: pipeline.ID, Provider: model.PipelineProviderDAG, TriggeredBy: "admin"}
	if err := db.AutoMigrate(&model.PipelineRun{}); err != nil {
		t.Fatalf("迁移运行表失败: %v", err)
	}
	if err := db.Create(run).Error; err != nil {
		t.Fatalf("种子运行写入失败: %v", err)
	}
	runNode := &model.PipelineRunNode{
		RunID: run.ID, NodeID: node.ID, NodeName: "deploy-rot-run",
		NodeType: "deploy", ConfigSnapshot: model.JSONMap{"password": "run-password", "webhook_url": "https://hook.example/send?key=run-hook"},
	}
	if err := db.Create(runNode).Error; err != nil {
		t.Fatalf("种子运行节点写入失败: %v", err)
	}

	if _, err := Run(db, reencryptOldKey, reencryptNewKey, false); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	var rawNode struct {
		Config model.JSONMap `gorm:"column:config"`
	}
	if err := db.Table("pipeline_nodes").Select("config").Where("id = ?", node.ID).Scan(&rawNode).Error; err != nil {
		t.Fatalf("读回节点失败: %v", err)
	}
	if got, err := crypto.Decrypt(rawNode.Config["password"].(string)); err != nil || got != "db-password" {
		t.Errorf("节点 password 应可用新密钥解密: got %q err=%v", got, err)
	}
	if rawNode.Config["image"] != "repo/app:v1" {
		t.Errorf("非敏感键不得被动加密: %v", rawNode.Config["image"])
	}
	if rawNode.Config["private_key"] != "" {
		t.Errorf("空敏感键应保持空串: %v", rawNode.Config["private_key"])
	}
	if got, err := crypto.Decrypt(rawNode.Config["webhook_url"].(string)); err != nil || got != "https://hook.example/send?key=node-hook" {
		t.Errorf("节点 webhook_url 应可用新密钥解密: got %q err=%v", got, err)
	}
	var rawRun struct {
		ConfigSnapshot model.JSONMap `gorm:"column:config_snapshot"`
	}
	if err := db.Table("pipeline_run_nodes").Select("config_snapshot").Where("id = ?", runNode.ID).Scan(&rawRun).Error; err != nil {
		t.Fatalf("读回运行节点失败: %v", err)
	}
	if got, err := crypto.Decrypt(rawRun.ConfigSnapshot["password"].(string)); err != nil || got != "run-password" {
		t.Errorf("快照 password 应可用新密钥解密: got %q err=%v", got, err)
	}
	if got, err := crypto.Decrypt(rawRun.ConfigSnapshot["webhook_url"].(string)); err != nil || got != "https://hook.example/send?key=run-hook" {
		t.Errorf("快照 webhook_url 应可用新密钥解密: got %q err=%v", got, err)
	}
}

// 轮换覆盖自检：CoveredColumns 必须登记 application_secrets.data_encrypted（P0-2）
func TestCoveredColumnsIncludeApplicationSecrets(t *testing.T) {
	covered := CoveredColumns()
	cols, ok := covered["application_secrets"]
	if !ok {
		t.Fatal("CoveredColumns 未登记 application_secrets（轮换盲区）")
	}
	found := false
	for _, c := range cols {
		if c == "data_encrypted" {
			found = true
		}
	}
	if !found {
		t.Errorf("application_secrets 覆盖列 = %v, want 含 data_encrypted", cols)
	}
}

// 场景：application_secrets.data_encrypted 用旧密钥密文落库，轮换后必须可用新密钥解密且旧密钥不可解
func TestRunRotatesApplicationSecrets(t *testing.T) {
	db := reencryptTestDB(t)
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	sec := &model.ApplicationSecret{
		ApplicationID: uuid.NewString(),
		EnvironmentID: uuid.NewString(),
		SecretName:    "biz-secret-rot",
		Description:   "db creds",
		CreatedBy:     "admin",
		UpdatedBy:     "admin",
	}
	wantData := map[string]string{
		"DATABASE_URL":    "postgres://app:s3cr3t@db.local:5432/app",
		"JWT_SIGNING_KEY": "jwt-signing-key-value-12345",
	}
	if err := sec.SetPlainData(wantData); err != nil {
		t.Fatalf("SetPlainData 失败: %v", err)
	}
	if err := db.Create(sec).Error; err != nil {
		t.Fatalf("写入 application_secret 失败: %v", err)
	}

	n, err := Run(db, reencryptOldKey, reencryptNewKey, false)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if n < 1 {
		t.Fatalf("processed = %d, want >= 1", n)
	}

	var raw struct {
		DataEncrypted string `gorm:"column:data_encrypted"`
	}
	if err := db.Table("application_secrets").Select("data_encrypted").Where("id = ?", sec.ID).Scan(&raw).Error; err != nil {
		t.Fatalf("读回 application_secrets.data_encrypted 失败: %v", err)
	}
	if !crypto.IsEncrypted(raw.DataEncrypted) {
		t.Fatalf("轮换后 data_encrypted 非密文形态: %q", raw.DataEncrypted)
	}

	// 旧密钥应无法解密新密文
	if err := crypto.Init(reencryptOldKey); err != nil {
		t.Fatalf("旧密钥非法: %v", err)
	}
	if _, err := crypto.Decrypt(raw.DataEncrypted); err == nil {
		t.Fatal("轮换后密文不应仍能用旧密钥解密")
	}

	// 新密钥应完整解密并还原原始键值
	if err := crypto.Init(reencryptNewKey); err != nil {
		t.Fatalf("新密钥非法: %v", err)
	}
	var reloaded model.ApplicationSecret
	if err := db.First(&reloaded, "id = ?", sec.ID).Error; err != nil {
		t.Fatalf("新密钥下加载 application_secret 失败: %v", err)
	}
	gotData, err := reloaded.GetPlainData()
	if err != nil {
		t.Fatalf("GetPlainData 失败: %v", err)
	}
	for k, wv := range wantData {
		if gotData[k] != wv {
			t.Fatalf("key %s = %q, want %q", k, gotData[k], wv)
		}
	}
}
