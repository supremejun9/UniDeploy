# Changelog

本项目遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/) 格式。

## [1.1.0] - 2026-09-23

### 新增

**存量应用自动接管功能（Phase 5.8）**——将集群中已存在的 Deployment 纳入 GitOps 管理，全程不修改集群负载：

- 扫描指定环境的 Deployment，自动判定可接管 / 已纳管 / 被管理，并按镜像特征匹配模板
- 自动反推 values（镜像/副本数/端口/env/资源限额/探针等）并生成 Chart.yaml 与 meta.yaml
- 渲染一致性验证：本地 `helm template` 渲染与现网 Deployment 结构化 diff，差异分级 none/minor/major（major 拒绝接管）
- 写入 GitLab 应用模板仓：三件套（values/Chart/meta）单次 commits API 原子提交，冲突需显式 overwrite
- 创建 ArgoCD Application（multi-source `$values` 引用）：创建时 auto-sync 关闭，首次 Sync 确认 Synced/Healthy 且无资源变更后再开启（prune/selfHeal 均 false）
- 支持批量接管、失败重试（任务级）、整批回滚（删 Application 与 Git 文件，集群 Deployment 保留）
- GitLab 仓库配置管理：CRUD + 测试连接（purpose=template），Token AES-GCM 加密落库
- 4 套通用 Helm 模板（java-springboot / go-generic / node-generic / generic）与上传脚本 `scripts/upload-templates.sh`
- 前端：接管扫描/预览/任务三页面（3s 轮询）与 GitLab 仓库设置页
- 文档：架构文档、运维手册、用户手册、上线检查清单、手动验证文档

### 修复

- GitLabRepo / TakeoverTask / TakeoverItem 模型缺 `TableName()`，GORM 默认复数化生成 `git_lab_repos` 等错误表名，与 `0026_takeover.sql` 迁移不一致
- `gitlab.NewClient` 未剥离 URL 中的项目路径（如 `.../group/repo.git`），导致后续 API 拼接出错误路径返回 404
- `DB_AUTO_MIGRATE=true` 时 AutoMigrate 缺少 takeover 相关模型，开发环境建表不完整
- 通用模板渲染完整度不足导致接管误判 major：补齐 Deployment 元数据用户标签（`extraMetaLabels`，如 business/team）、`spec.strategy` 滚动更新策略、initContainers 的 `imagePullPolicy`（按容器自身镜像推导）与 `securityContext` 渲染；容器字段白名单同步扩展
- 模板匹配新增 Java 运行时环境变量特征（`JAVA_OPTS`/`JAVA_HOME`/`SPRING_PROFILES_ACTIVE`/`JAVA_TOOL_OPTIONS`/`CATALINA_HOME`），镜像名无特征的自研镜像不再落到 generic 兜底
- `upload-templates.sh` 使用 GitLab commits API 不存在的 `upsert` action（改为按文件存在性选择 `create`/`update`）、变量引用紧邻全角括号导致 bash 解析失败

[1.1.0]: https://gitlab.bitv-ex.com/devops/UniDeploy/-/compare/1.0.0...1.1.0
