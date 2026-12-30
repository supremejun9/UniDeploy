# 数据库迁移说明

## 版本号规则

迁移文件命名 `NNNN_description.sql`，`NNNN` 为四位连续版本号，按升序执行；
版本号与执行顺序记录在 `schema_migrations` 表，重复执行由 migrator 跳过。

## 已知缺号：0050

`0049_approval_steps_order_positive.sql` 之后直接是 `0051_user_identities.sql`，
**0050 号位从未发布**：该编号曾分配给一个中途放弃的方案（不保留任何痕迹），
为避免与「可能存在于某些环境备份中的 0050 记录」冲突，编号被永久跳过。

- migrator 只按文件实际版本号排序执行，缺号不影响任何环境的前进或回放；
- 禁止回填 0050：若某环境的 `schema_migrations` 已记录 0050（不存在此文件），
  回填会因版本号冲突被 migrator 拒绝，并阻塞后续迁移执行。

新增迁移从当前最大版本号 +1 开始（当前为 `0090`，共 89 个迁移脚本），不要复用历史缺号。

## 编写约定

- 必须幂等：`IF NOT EXISTS` / `IF EXISTS` / `DO $$` 条件块，迁移可能因
  执行与记录间的间隙被重放（见 `pkg/database/migrator.go`）。
- `CREATE INDEX CONCURRENTLY` 不能在事务内执行：含 CIC 的文件自动走
  非事务逐语句路径（语句切分见 `pkg/database/sql_split.go`，字符串/注释/
  dollar-quote 内的分号不会错切），CIC 执行后会校验 `indisvalid`。
- 每个迁移文件末尾以注释保留对称回滚语句（`-- 对称回滚: ...`，仅作文档）。
- 列类型与 `internal/model` 的 GORM tag 保持一致（如 UUID 列写 `type:uuid`），
  避免 AutoMigrate（测试库）与迁移（生产库）产出不同形态。
