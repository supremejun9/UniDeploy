package integration

import (
	"context"
	"io/fs"
	"testing"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/migrations"
)

// TestTakeoverItemNullableUUIDColumns 0078 列类型升级 + nullableuuid serializer 语义：
//   - takeover_items.application_id / environment_id 已升级为原生 uuid
//     （测试库走 AutoMigrate 按新 tag 建列；存量库走 0078 迁移，幂等块按
//     information_schema 跳过，两路径终态一致）
//   - 空串写 NULL（历史 ” 哨兵语义由 NULL 承接）、NULL 读回空串
//   - repository 同款 IS NULL 谓词可命中空串写入的行
//
// 注意：information_schema 查询必须限定 current_schema()——测试库同名残留表
// 散布在其他 ut_* schema，裸查会跨 schema 命中旧 varchar 列造成误报。
func TestTakeoverItemNullableUUIDColumns(t *testing.T) {
	var appType, envType string
	if err := testDB.Raw(
		`SELECT data_type FROM information_schema.columns WHERE table_name = 'takeover_items' AND table_schema = current_schema() AND column_name = 'application_id'`,
	).Scan(&appType).Error; err != nil {
		t.Fatal(err)
	}
	if err := testDB.Raw(
		`SELECT data_type FROM information_schema.columns WHERE table_name = 'takeover_items' AND table_schema = current_schema() AND column_name = 'environment_id'`,
	).Scan(&envType).Error; err != nil {
		t.Fatal(err)
	}
	if appType != "uuid" || envType != "uuid" {
		t.Fatalf("takeover_items 列应为 uuid，实际 application_id=%s environment_id=%s", appType, envType)
	}

	envID := "00000000-0000-0000-0000-00000000e078"
	taskID := "00000000-0000-0000-0000-00000000f078"
	itemID := "00000000-0000-0000-0000-00000000d078"
	appID := "00000000-0000-0000-0000-00000000a078"
	t.Cleanup(func() {
		testDB.Where("id = ?", itemID).Delete(&model.TakeoverItem{})
		testDB.Where("id = ?", taskID).Delete(&model.TakeoverTask{})
		testDB.Unscoped().Where("id = ?", envID).Delete(&model.Environment{})
	})

	if err := testDB.Create(&model.Environment{
		ID: envID, Name: "tk-uuid-0078", K8sClusterURL: "https://k8s-0078.example.com",
		K8sKubeconfig: "fake", ArgoCDURL: "https://argo-0078.example.com", ArgoCDToken: "t",
	}).Error; err != nil {
		t.Fatalf("创建环境失败: %v", err)
	}
	if err := testDB.Create(&model.TakeoverTask{
		ID: taskID, EnvID: envID, Status: model.TakeoverStatusSuccess,
	}).Error; err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// 空串 ApplicationID → 列值 NULL
	item := &model.TakeoverItem{
		ID: itemID, TaskID: taskID, AppName: "tk-uuid-svc", Namespace: "tk-uuid-ns",
		Status: model.TakeoverStatusSuccess, ApplicationID: "",
	}
	if err := testDB.Create(item).Error; err != nil {
		t.Fatalf("空串 ApplicationID 写入失败（应为 NULL）: %v", err)
	}
	var nullCount int64
	if err := testDB.Raw(
		`SELECT count(*) FROM takeover_items WHERE id = ? AND application_id IS NULL`, itemID,
	).Scan(&nullCount).Error; err != nil {
		t.Fatal(err)
	}
	if nullCount != 1 {
		t.Fatalf("空串应写为 NULL，IS NULL 命中 %d 行", nullCount)
	}

	// 读回：NULL → 空串（业务代码以 string 比较，零改动）
	var readBack model.TakeoverItem
	if err := testDB.First(&readBack, "id = ?", itemID).Error; err != nil {
		t.Fatal(err)
	}
	if readBack.ApplicationID != "" || readBack.EnvironmentID != "" {
		t.Fatalf("NULL 应读回空串，实际 application_id=%q environment_id=%q", readBack.ApplicationID, readBack.EnvironmentID)
	}

	// 登记后写入合法 uuid，读回一致
	readBack.ApplicationID = appID
	readBack.EnvironmentID = envID
	if err := testDB.Save(&readBack).Error; err != nil {
		t.Fatalf("uuid 写入失败: %v", err)
	}
	var stored string
	if err := testDB.Raw(`SELECT application_id::text FROM takeover_items WHERE id = ?`, itemID).Scan(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored != appID {
		t.Fatalf("uuid 落库不一致: %s", stored)
	}

	// repository claim 同款 IS NULL 谓词：uuid 行不再命中
	var claimCount int64
	if err := testDB.Model(&model.TakeoverItem{}).Where(
		"status = ? AND application_id IS NULL AND cleanup_target IS NULL", model.TakeoverStatusSuccess,
	).Where("id = ?", itemID).Count(&claimCount).Error; err != nil {
		t.Fatal(err)
	}
	if claimCount != 0 {
		t.Fatalf("已登记行不应命中 IS NULL 谓词，命中 %d 行", claimCount)
	}

	// 合法 uuid 写入后再次保存仍可空化（回归到未登记）
	readBack.ApplicationID = ""
	if err := testDB.Save(&readBack).Error; err != nil {
		t.Fatalf("置空串写 NULL 失败: %v", err)
	}
	if err := testDB.Raw(
		`SELECT count(*) FROM takeover_items WHERE id = ? AND application_id IS NULL`, itemID,
	).Scan(&nullCount).Error; err != nil {
		t.Fatal(err)
	}
	if nullCount != 1 {
		t.Fatalf("再次置空应写 NULL，IS NULL 命中 %d 行", nullCount)
	}
}

// TestTakeoverUUIDMigration0078Conversion 独立 schema 内复刻 0027 老 varchar
// 形态（NOT NULL DEFAULT ”）实跑 0078，验证转换分支而非幂等跳过分支：
//   - 列约束先退场（DROP DEFAULT / DROP NOT NULL）后清洗，置 NULL 不撞非空约束
//   - 空串与非法脏串 → NULL，合法 UUID 原样保留
//   - 终态列类型 uuid 且可空
//
// 用独立 schema + 单连接 SET search_path 执行，不污染测试库主 schema。
func TestTakeoverUUIDMigration0078Conversion(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	const schemaName = "ut_0078_fix"
	t.Cleanup(func() {
		testDB.Exec("DROP SCHEMA IF EXISTS " + schemaName + " CASCADE")
	})
	if err := testDB.Exec("DROP SCHEMA IF EXISTS " + schemaName + " CASCADE").Error; err != nil {
		t.Fatal(err)
	}
	if err := testDB.Exec("CREATE SCHEMA " + schemaName).Error; err != nil {
		t.Fatal(err)
	}

	sqlDB, err := testDB.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sqlDB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var origSearchPath string
	if err := conn.QueryRowContext(ctx, "SHOW search_path").Scan(&origSearchPath); err != nil {
		t.Fatal(err)
	}
	// 归还前必须恢复原 search_path：连接会回到 testDB 连接池，残留的
	// fixture schema 路径（且随后被 DROP）会让后续测试 42P01
	defer conn.Close()
	defer func() {
		_, _ = conn.ExecContext(ctx, "SELECT set_config('search_path', $1, false)", origSearchPath)
	}()
	if _, err := conn.ExecContext(ctx, "SET search_path = "+schemaName); err != nil {
		t.Fatal(err)
	}

	legacy := `CREATE TABLE takeover_items (
		id uuid PRIMARY KEY,
		task_id uuid,
		app_name varchar(128) NOT NULL DEFAULT '',
		namespace varchar(128) NOT NULL DEFAULT '',
		status varchar(32) NOT NULL DEFAULT '',
		application_id varchar(64) NOT NULL DEFAULT '',
		environment_id varchar(64)
	)`
	if _, err := conn.ExecContext(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		id    string
		appID string
		envID *string
	}{
		{"00000000-0000-0000-0000-000000007801", "", strPtr("")},                                                                         // 双空串哨兵
		{"00000000-0000-0000-0000-000000007802", "00000000-0000-0000-0000-00000000a078", strPtr("00000000-0000-0000-0000-00000000e078")}, // 合法 UUID
		{"00000000-0000-0000-0000-000000007803", "legacy-app-name", strPtr("not-a-uuid")},                                                // 非法脏串
	}
	for _, r := range rows {
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO takeover_items (id, app_name, namespace, status, application_id, environment_id) VALUES ($1, 'svc', 'ns', 'success', $2, $3)`,
			r.id, r.appID, r.envID,
		); err != nil {
			t.Fatal(err)
		}
	}

	legacySQL, err := fs.ReadFile(migrations.FS, "0078_takeover_items_uuid.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(legacySQL)); err != nil {
		t.Fatalf("0078 应能在 varchar 老形态上执行成功: %v", err)
	}

	assertType := func(col string) {
		t.Helper()
		var dataType string
		var isNullable string
		if err := conn.QueryRowContext(ctx,
			`SELECT data_type, is_nullable FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'takeover_items' AND column_name = $1`,
			col,
		).Scan(&dataType, &isNullable); err != nil {
			t.Fatal(err)
		}
		if dataType != "uuid" || isNullable != "YES" {
			t.Fatalf("%s 应为可空 uuid，实际 type=%s nullable=%s", col, dataType, isNullable)
		}
	}
	assertType("application_id")
	assertType("environment_id")

	var emptyApp, emptyEnv, validApp, validEnv, dirtyApp, dirtyEnv *string
	if err := conn.QueryRowContext(ctx,
		`SELECT application_id::text, environment_id::text FROM takeover_items WHERE id = $1`, rows[0].id,
	).Scan(&emptyApp, &emptyEnv); err != nil {
		t.Fatal(err)
	}
	if emptyApp != nil || emptyEnv != nil {
		t.Fatalf("空串应转 NULL，实际 app=%v env=%v", emptyApp, emptyEnv)
	}
	if err := conn.QueryRowContext(ctx,
		`SELECT application_id::text, environment_id::text FROM takeover_items WHERE id = $1`, rows[1].id,
	).Scan(&validApp, &validEnv); err != nil {
		t.Fatal(err)
	}
	if validApp == nil || *validApp != rows[1].appID || validEnv == nil || *validEnv != *rows[1].envID {
		t.Fatalf("合法 UUID 应保留，实际 app=%v env=%v", validApp, validEnv)
	}
	if err := conn.QueryRowContext(ctx,
		`SELECT application_id::text, environment_id::text FROM takeover_items WHERE id = $1`, rows[2].id,
	).Scan(&dirtyApp, &dirtyEnv); err != nil {
		t.Fatal(err)
	}
	if dirtyApp != nil || dirtyEnv != nil {
		t.Fatalf("非法脏串应转 NULL，实际 app=%v env=%v", dirtyApp, dirtyEnv)
	}
}

func strPtr(s string) *string { return &s }
