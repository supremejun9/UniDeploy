# 任务包 03：密钥、依赖与 SSRF 补丁（R02+R16+R17）

## 目标

处理三项安全债务：真实密钥明文落盘的代码侧配套（重加密迁移工具）、前端依赖锁定、registry 客户端 SSRF/路径注入补丁。

## 任务

### R02 密钥重加密迁移工具（代码部分；密钥轮换的运维操作由人执行）

1. 新增 `backend/cmd/reencrypt/main.go`：读旧 `SECRET_ENCRYPT_KEY`（环境变量 `OLD_ENCRYPT_KEY`）与新密钥（`NEW_ENCRYPT_KEY`），遍历 `environments.kubeconfig/argocd_*`、`registry_credentials.secret`、`system_settings` 中加密字段（识别加密字段的参考：`internal/model/environment.go:52-61` 的 GORM 钩子、`internal/model/registry_credential.go:33-60`），逐行解密后用新密钥加密回写，单行失败即中止并报告 ID，全量在一个事务内提交。
2. 支持 dry-run 模式（`--dry-run` 只校验可解密性不改库）。
3. 单元测试：临时 SQLite 或 mock 不合适（用了 PG 特有功能则用 testcontainers 不引入，直接写集成测试进 `tests/integration/reencrypt_test.go`，造两条加密记录→跑工具→断言新密钥可解、旧密钥不可解）。
4. 在 `deploy/.env.example` 顶部加注释块说明密钥轮换步骤（生成新密钥→停写→跑 reencrypt→换 env→重启）。

### R16 前端依赖锁定

1. `frontend/` 下生成并提交 `package-lock.json`（npm install --package-lock-only 后 npm ci 验证）。
2. `frontend/Dockerfile` 将 `npm install` 回退分支删除，仅保留 `npm ci`，构建失败即失败。
3. axios 固定到当前锁定的确切版本（去掉 `^`），并在 CI 前端 job 里确认无 high 级 `npm audit --omit=dev` 告警（加一条 audit 步骤，只报告不阻断，注释说明后续收紧）。

### R17 SSRF 与路径注入补丁

1. `backend/internal/registry/endpoint_guard.go`：
   - 增加 URL 校验时对 host 做 DNS 解析，解析出的全部 IP 复查黑名单（含 169.254.0.0/16、127.0.0.0/8、10/8、172.16/12、192.168/16、::1、fc00::/7、链路本地）；
   - 提供可注入的 resolver 以便测试。
2. 所有 registry 客户端 http.Client 统一加 `CheckRedirect`：重定向次数上限 3，且每一跳的目标 URL 重新走 endpoint_guard 校验（302 跳内网即拒绝）。
3. `backend/internal/registry/dockerhub.go` 与 `huaweicloud_swr.go`：repo/project_id/tag 拼 URL 处全部 `url.PathEscape`（对齐 harbor.go:49 的做法）；新增针对含 `?`、`#`、`%2F`、`..` 的 repo 名单元测试。
4. 单元测试进各 client 的既有 _test.go 文件，不新建包。

## 禁区

- 不改 `pkg/crypto/aes.go` 加密算法与密文格式（迁移工具只换密钥不换格式）。
- 不改 endpoint_guard 的黑名单语义为白名单（保持现有黑名单+新增解析复查）。
- 不升级任何 Go 依赖版本。

## 验收标准

- `go test -race ./internal/registry/...` 全绿且新增用例覆盖 DNS 复查（用假 resolver 指向内网 IP）、重定向到内网被拒、PathEscape；
- reencrypt 集成测试通过；
- `frontend` 下存在 package-lock.json 且 `npm ci && npm run build` 成功。
