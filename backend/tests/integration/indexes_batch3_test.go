package integration

import (
	"strings"
	"testing"

	"github.com/unideploy/unideploy/migrations"
	"github.com/unideploy/unideploy/pkg/database"
)

// 批次 3 索引补充（spec 3.6）：独立库全量迁移后验证 0045~0047 产物，
// 并以 EXPLAIN 断言部署列表「应用+环境过滤 + created_at DESC 排序」命中复合索引

func TestBatch3Indexes(t *testing.T) {
	if testDB == nil {
		t.Skip("集成测试未初始化")
	}
	db := freshMigrateDB(t, "indexes_batch3")
	dsn := migrateTestDSN(t, "indexes_batch3")
	if _, _, err := database.RunMigrationsFS(migrations.FS, ".", dsn); err != nil {
		t.Fatalf("全量迁移失败: %v", err)
	}

	t.Run("0045~0047 三个索引均落库", func(t *testing.T) {
		for _, idx := range []string{
			"idx_platform_events_status_created",
			"idx_platform_events_created",
			"idx_deployments_app_env_created",
		} {
			if n := countMigrations(t, db, "SELECT COUNT(*) FROM pg_indexes WHERE schemaname='public' AND indexname='"+idx+"'"); n != 1 {
				t.Fatalf("批次3 产物索引缺失: %s", idx)
			}
		}
	})

	t.Run("部署列表查询命中复合索引", func(t *testing.T) {
		const (
			appHit = "00000000-0000-0000-0000-000000000001"
			envHit = "00000000-0000-0000-0000-000000010001"
		)
		if _, err := db.Exec(`
			INSERT INTO applications (id, name, git_repo, created_by)
			SELECT ('00000000-0000-0000-0000-00000000' || lpad(g::text, 4, '0'))::uuid, 'app' || g, 'https://example.com/app' || g || '.git', 'tester'
			FROM generate_series(1, 6) AS g;
			INSERT INTO environments (id, name, k8s_cluster_url, k8s_kubeconfig, argocd_url, argocd_token, registry_url)
			SELECT ('00000000-0000-0000-0000-00000001' || lpad(g::text, 4, '0'))::uuid, 'env' || g, 'https://k8s.example.com', 'c3R1dWI=', 'https://argo.example.com', 'tok', 'https://reg.example.com'
			FROM generate_series(1, 8) AS g;
		`); err != nil {
			t.Fatalf("插入应用/环境失败: %v", err)
		}
		// 分布贴近生产：目标 app 内多环境各 250 行、其余 app 共 25k 行随机散布 env。
		// 单列 environment_id 索引对命中 env 的选择率高估（全表散布），
		// 复合索引两列等值过滤 + 索引序满足排序，规划器稳定选它
		if _, err := db.Exec(`
			INSERT INTO deployment_records (id, application_id, environment_id, image_tag, operator, status, created_at)
			SELECT gen_random_uuid(), $1::uuid, $2::uuid, 'v1.0.0', 'tester', 'success', LOCALTIMESTAMP - ((g.i + 40000) || ' minutes')::interval
			FROM generate_series(1, 30) AS g(i)
			UNION ALL
			SELECT gen_random_uuid(), $1::uuid, e.id, 'v1.0.0', 'tester', 'success', LOCALTIMESTAMP - ((g.i * 8 + e.rn * 60) || ' minutes')::interval
			FROM generate_series(1, 250) AS g(i) CROSS JOIN (SELECT id, row_number() OVER (ORDER BY id) + 1 AS rn FROM environments WHERE id <> $2::uuid) e
			UNION ALL
			SELECT gen_random_uuid(), ('00000000-0000-0000-0000-00000000' || lpad(((g.i % 5) + 2)::text, 4, '0'))::uuid, ('00000000-0000-0000-0000-00000001' || lpad(((g.i % 8) + 1)::text, 4, '0'))::uuid, 'v1.0.0', 'tester', 'success', LOCALTIMESTAMP - ((g.i % 40000) || ' minutes')::interval
			FROM generate_series(1, 25000) AS g(i)
		`, appHit, envHit); err != nil {
			t.Fatalf("插入部署记录失败: %v", err)
		}
		if _, err := db.Exec("ANALYZE deployment_records"); err != nil {
			t.Fatalf("ANALYZE 失败: %v", err)
		}

		rows, err := db.Query(
			`EXPLAIN SELECT id FROM deployment_records WHERE application_id = $1 AND environment_id = $2 ORDER BY created_at DESC`,
			appHit, envHit,
		)
		if err != nil {
			t.Fatalf("EXPLAIN 失败: %v", err)
		}
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line)
			plan.WriteString("\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(plan.String(), "idx_deployments_app_env_created") {
			t.Fatalf("部署列表查询未命中 idx_deployments_app_env_created，plan:\n%s", plan.String())
		}
	})
}
