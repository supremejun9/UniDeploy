package service

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/unideploy/unideploy/internal/kustomize"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/registry"
	"github.com/unideploy/unideploy/pkg/errx"
)

// CrossRegistryCredential 跨仓镜像流式同步凭据（与 Track B1 registry.SyncImageAcrossRegistries 解耦）。
type CrossRegistryCredential struct {
	Type                  string
	RegistryURL           string
	Username              string
	Secret                string
	Region                string
	ProjectID             string
	InsecureSkipTLSVerify bool
}

// CrossRegistrySyncRequest 跨镜像仓库流式同步请求。
type CrossRegistrySyncRequest struct {
	SourceRef          string
	TargetRef          string
	SourceCred         *CrossRegistryCredential
	TargetCred         *CrossRegistryCredential
	InsecureSkipVerify bool
}

// CrossRegistrySyncResult 跨镜像仓库流式同步结果。
type CrossRegistrySyncResult struct {
	SourceDigest string `json:"source_digest"`
	TargetDigest string `json:"target_digest"`
	Copied       bool   `json:"copied"`
	Skipped      bool   `json:"skipped"`
}

// CrossRegistryImageSyncer 跨镜像仓库同步函数签名（由 main/wire.go 注入 registry.SyncImageAcrossRegistries）。
type CrossRegistryImageSyncer func(ctx context.Context, req CrossRegistrySyncRequest) (*CrossRegistrySyncResult, error)

// SetCrossRegistrySyncer 注入跨仓流式镜像同步器（与 Track B1 零编译依赖解耦）。
func (s *DeploymentService) SetCrossRegistrySyncer(syncer CrossRegistryImageSyncer) {
	s.crossRegistrySyncer = syncer
}

// SetMemberService 装配应用成员归属服务（含项目组继承，供 CanOperateAppInEnv 判定）。
func (s *DeploymentService) SetMemberService(m *ApplicationMemberService) {
	s.members = m
}

// PromotePortDiff 晋升预检中检测到的 Service 端口差异。
type PromotePortDiff struct {
	ServiceName string `json:"service_name"`
	SourcePort  int32  `json:"source_port,omitempty"`
	TargetPort  int32  `json:"target_port,omitempty"`
	DiffType    string `json:"diff_type"` // missing_in_target | port_mismatch | extra_in_target
	Message     string `json:"message"`
}

// PromoteProbeDiff 晋升预检中检测到的 ReadinessProbe 就绪探针差异。
type PromoteProbeDiff struct {
	Field       string `json:"field"`
	SourceValue string `json:"source_value,omitempty"`
	TargetValue string `json:"target_value,omitempty"`
	Message     string `json:"message"`
}

// PromotePreviewResult 跨环境晋升预检结果（GET /deployments/:id/promote-preview）。
type PromotePreviewResult struct {
	SourceEnvName           string             `json:"source_env_name"`
	TargetEnvName           string             `json:"target_env_name"`
	ImageTag                string             `json:"image_tag"`
	ImageDigest             string             `json:"image_digest,omitempty"`
	CrossRegistrySyncNeeded bool               `json:"cross_registry_sync_needed"`
	SourceRegistry          string             `json:"source_registry,omitempty"`
	TargetRegistry          string             `json:"target_registry,omitempty"`
	MissingEnvKeys          []string           `json:"missing_env_keys"`
	PortDiffs               []PromotePortDiff  `json:"port_diffs"`
	ProbeDiffs              []PromoteProbeDiff `json:"probe_diffs"`
	TargetHPAManaged        bool               `json:"target_hpa_managed"`
}

// InspectEnvManifests 读取应用在指定环境的 envs/<env>/<app>/ 清单并返回 krusty 渲染摘要与绑定行。
func (s *ApplicationService) InspectEnvManifests(ctx context.Context, appID, envID string) (*kustomize.ManifestSummary, *model.ApplicationGitOpsBinding, error) {
	t, err := s.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return nil, nil, err
	}
	snap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, nil, valuesGitError(err)
	}
	sum, err := kustomize.InspectManifests(snap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil, nil, errx.Validation("Kustomize 清单无法渲染: " + err.Error())
	}
	return sum, t.binding, nil
}

// ResolveEnvRegistrySyncInfo 解析应用在指定环境的镜像仓库地址（不含 tag）及对应认证凭据（供跨仓同步用）。
func (s *ApplicationService) ResolveEnvRegistrySyncInfo(ctx context.Context, app *model.Application, envID string) (repoRef string, cred *CrossRegistryCredential) {
	if app == nil {
		return "", nil
	}
	if r, err := s.ValuesImageRepositoryForEnv(ctx, app.ID, envID); err == nil && strings.TrimSpace(r) != "" {
		repoRef = strings.TrimSpace(r)
	}
	cfg, _ := s.effectiveBuildConfig(ctx, app, envID)
	if cfg != nil && cfg.RegistryCredentialID != "" && s.creds != nil {
		if rc, err := s.creds.FindByID(ctx, cfg.RegistryCredentialID); err == nil && rc != nil {
			cred = &CrossRegistryCredential{
				Type:                  rc.Type,
				RegistryURL:           rc.RegistryURL,
				Username:              rc.Username,
				Secret:                rc.Secret,
				Region:                rc.Region,
				ProjectID:             rc.ProjectID,
				InsecureSkipTLSVerify: rc.InsecureSkipTLSVerify,
			}
			if repoRef == "" {
				regURL, _ := applicationRegistryURL(cfg.RegistryURL, rc.RegistryURL)
				_, pfx := registry.SplitBaseAndPrefix(regURL)
				rp := registry.JoinRepo(pfx, app.Name)
				if h := credentialRegistryHost(*rc); h != "" && rp != "" {
					repoRef = h + "/" + rp
				}
			}
		}
	}
	if repoRef == "" && cfg != nil && cfg.RegistryType != "" {
		_, pfx := registry.SplitBaseAndPrefix(cfg.RegistryURL)
		rp := registry.JoinRepo(pfx, app.Name)
		if h := credentialRegistryHost(model.RegistryCredential{Type: cfg.RegistryType, RegistryURL: cfg.RegistryURL}); h != "" && rp != "" {
			repoRef = h + "/" + rp
		}
	}
	if cred == nil && repoRef != "" && s.creds != nil {
		host, _ := normalizedImageLocation(repoRef)
		if creds, err := s.creds.List(ctx); err == nil {
			for i := range creds {
				if credentialRegistryHost(creds[i]) == host {
					rc := creds[i]
					cred = &CrossRegistryCredential{
						Type:                  rc.Type,
						RegistryURL:           rc.RegistryURL,
						Username:              rc.Username,
						Secret:                rc.Secret,
						Region:                rc.Region,
						ProjectID:             rc.ProjectID,
						InsecureSkipTLSVerify: rc.InsecureSkipTLSVerify,
					}
					break
				}
			}
		}
	}
	return repoRef, cred
}

// PreviewPromote 跨环境晋升预检：比对源与目标环境清单，返回缺失环境变量 Key（绝不暴露值）、
// 端口/探针差异、目标 HPA 状态以及是否需要跨镜像仓库流式同步。
func (s *DeploymentService) PreviewPromote(ctx context.Context, sourceID, targetEnvID string) (*PromotePreviewResult, error) {
	targetEnvID = strings.TrimSpace(targetEnvID)
	if targetEnvID == "" {
		return nil, errx.Validation("请选择要晋升的目标环境（target_environment_id）")
	}
	source, err := s.deploys.FindByID(ctx, sourceID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("来源部署记录不存在")
		}
		return nil, err
	}
	if source.Status != model.DeploymentStatusSuccess {
		return nil, errx.Conflict("仅已成功上线的部署记录支持晋升预览")
	}
	if targetEnvID == source.EnvironmentID {
		return nil, errx.Validation("目标环境不能与来源环境相同")
	}
	sourceEnv, err := s.envs.FindByID(ctx, source.EnvironmentID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("来源环境不存在")
		}
		return nil, err
	}
	targetEnv, err := s.envs.FindByID(ctx, targetEnvID)
	if err != nil {
		if errors.Is(err, model.ErrEnvironmentNotFound) {
			return nil, errx.NotFound("目标环境不存在")
		}
		return nil, err
	}
	if targetEnv.IsHost() {
		return nil, errx.Validation("环境晋升仅支持 K8s / GitOps 目标环境")
	}
	app, err := s.apps.FindByID(ctx, source.ApplicationID)
	if err != nil {
		if errors.Is(err, model.ErrApplicationNotFound) {
			return nil, errx.NotFound("应用不存在")
		}
		return nil, err
	}

	out := &PromotePreviewResult{
		SourceEnvName:  sourceEnv.Name,
		TargetEnvName:  targetEnv.Name,
		ImageTag:       source.ImageTag,
		ImageDigest:    source.ImageDigest,
		MissingEnvKeys: []string{},
		PortDiffs:      []PromotePortDiff{},
		ProbeDiffs:     []PromoteProbeDiff{},
	}

	if s.applicationSvc != nil {
		srcSum, _, srcErr := s.applicationSvc.InspectEnvManifests(ctx, app.ID, sourceEnv.ID)
		tgtSum, tgtBinding, tgtErr := s.applicationSvc.InspectEnvManifests(ctx, app.ID, targetEnv.ID)
		if tgtBinding != nil && tgtBinding.HPAManaged {
			out.TargetHPAManaged = true
		}
		if tgtSum != nil && tgtSum.HPAManaged {
			out.TargetHPAManaged = true
		}
		if srcErr == nil && tgtErr == nil && srcSum != nil && tgtSum != nil {
			out.MissingEnvKeys = diffMissingEnvKeys(srcSum, tgtSum)
			out.PortDiffs = diffServicePorts(srcSum.Services, tgtSum.Services)
			out.ProbeDiffs = diffReadinessProbes(srcSum.ReadinessProbe, tgtSum.ReadinessProbe)
		}

		srcRepo, _ := s.applicationSvc.ResolveEnvRegistrySyncInfo(ctx, app, sourceEnv.ID)
		tgtRepo, _ := s.applicationSvc.ResolveEnvRegistrySyncInfo(ctx, app, targetEnv.ID)
		out.SourceRegistry = srcRepo
		out.TargetRegistry = tgtRepo
		if srcRepo != "" && tgtRepo != "" && !sameImageRepository(srcRepo, tgtRepo) {
			out.CrossRegistrySyncNeeded = true
		}
	}
	return out, nil
}

func diffMissingEnvKeys(src, tgt *kustomize.ManifestSummary) []string {
	srcContainer := targetContainerSummary(src)
	tgtContainer := targetContainerSummary(tgt)
	if srcContainer == nil {
		return []string{}
	}
	tgtKeys := make(map[string]struct{})
	if tgtContainer != nil {
		for _, e := range tgtContainer.Envs {
			if k := strings.TrimSpace(e.Name); k != "" {
				tgtKeys[k] = struct{}{}
			}
		}
	}
	seen := make(map[string]struct{})
	missing := make([]string, 0)
	for _, e := range srcContainer.Envs {
		k := strings.TrimSpace(e.Name)
		if k == "" {
			continue
		}
		if _, ok := tgtKeys[k]; !ok {
			if _, dup := seen[k]; !dup {
				seen[k] = struct{}{}
				missing = append(missing, k)
			}
		}
	}
	sort.Strings(missing)
	return missing
}

func diffServicePorts(srcSvcs, tgtSvcs []kustomize.ServicePortSummary) []PromotePortDiff {
	out := []PromotePortDiff{}
	srcPorts := make(map[int32]kustomize.ServicePortSummary, len(srcSvcs))
	tgtPorts := make(map[int32]kustomize.ServicePortSummary, len(tgtSvcs))
	for _, s := range srcSvcs {
		srcPorts[s.Port] = s
	}
	for _, t := range tgtSvcs {
		tgtPorts[t.Port] = t
	}
	for port, s := range srcPorts {
		if _, ok := tgtPorts[port]; !ok {
			out = append(out, PromotePortDiff{
				ServiceName: s.ServiceName,
				SourcePort:  port,
				DiffType:    "missing_in_target",
				Message:     fmt.Sprintf("源环境 Service 暴露端口 %d（targetPort=%s），目标环境未暴露该端口", port, s.TargetPort),
			})
		}
	}
	for port, t := range tgtPorts {
		if _, ok := srcPorts[port]; !ok {
			out = append(out, PromotePortDiff{
				ServiceName: t.ServiceName,
				TargetPort:  port,
				DiffType:    "extra_in_target",
				Message:     fmt.Sprintf("目标环境多出 Service 暴露端口 %d（targetPort=%s）", port, t.TargetPort),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourcePort != out[j].SourcePort {
			return out[i].SourcePort < out[j].SourcePort
		}
		return out[i].TargetPort < out[j].TargetPort
	})
	return out
}

func diffReadinessProbes(src, tgt *kustomize.ProbeSpec) []PromoteProbeDiff {
	out := []PromoteProbeDiff{}
	srcEnabled := src != nil && src.Enabled
	tgtEnabled := tgt != nil && tgt.Enabled
	if srcEnabled && !tgtEnabled {
		out = append(out, PromoteProbeDiff{
			Field:       "enabled",
			SourceValue: "true",
			TargetValue: "false",
			Message:     "源环境已配置 ReadinessProbe 就绪探针，目标环境尚未开启",
		})
		return out
	}
	if !srcEnabled && tgtEnabled {
		out = append(out, PromoteProbeDiff{
			Field:       "enabled",
			SourceValue: "false",
			TargetValue: "true",
			Message:     "目标环境已开启 ReadinessProbe，源环境未配置",
		})
		return out
	}
	if !srcEnabled && !tgtEnabled {
		return out
	}
	if src.Type != tgt.Type {
		out = append(out, PromoteProbeDiff{
			Field: "type", SourceValue: src.Type, TargetValue: tgt.Type,
			Message: fmt.Sprintf("就绪探针类型不一致：源 %s vs 目标 %s", src.Type, tgt.Type),
		})
	}
	if src.Path != tgt.Path {
		out = append(out, PromoteProbeDiff{
			Field: "path", SourceValue: src.Path, TargetValue: tgt.Path,
			Message: fmt.Sprintf("就绪探针路径不一致：源 %s vs 目标 %s", src.Path, tgt.Path),
		})
	}
	if src.Port != tgt.Port {
		out = append(out, PromoteProbeDiff{
			Field: "port", SourceValue: fmt.Sprint(src.Port), TargetValue: fmt.Sprint(tgt.Port),
			Message: fmt.Sprintf("就绪探针端口不一致：源 %d vs 目标 %d", src.Port, tgt.Port),
		})
	}
	return out
}

// ---- 双模式回滚预览（image_only vs full_directory）----

const (
	RollbackModeImageOnly     = "image_only"
	RollbackModeFullDirectory = "full_directory"
)

// RollbackFileChange 整目录回滚预览中的单文件变更项。
type RollbackFileChange struct {
	Path   string `json:"path"`
	Action string `json:"action"` // create | update | delete
}

// RollbackPreviewResult 回滚预览结果（GET /deployments/:id/rollback-preview）。
type RollbackPreviewResult struct {
	DeploymentID    string               `json:"deployment_id"`
	Mode            string               `json:"mode"`
	TargetImageTag  string               `json:"target_image_tag"`
	TargetCommitSHA string               `json:"target_commit_sha,omitempty"`
	CurrentImageTag string               `json:"current_image_tag,omitempty"`
	ChangedFiles    []RollbackFileChange `json:"changed_files"`
	RenderedDiff    string               `json:"rendered_diff"`
	HasChanges      bool                 `json:"has_changes"`
	Warning         string               `json:"warning,omitempty"`
}

// PreviewRollbackManifests 基于当前与历史 GitOps 目录计算回滚文件变更集与 krusty 渲染态 Diff。
func (s *ApplicationService) PreviewRollbackManifests(ctx context.Context, appID, envID, mode, targetImageTag, targetCommitSHA string) (*RollbackPreviewResult, error) {
	t, err := s.resolveEnvAppTarget(ctx, appID, envID)
	if err != nil {
		return nil, err
	}
	curSnap, err := readEnvAppDir(ctx, t.client, t.project, t.dir, t.branch)
	if err != nil {
		return nil, valuesGitError(err)
	}
	curSum, err := kustomize.InspectManifests(curSnap.files, t.binding.EffectiveWorkloadName(t.app.Name), t.binding.TargetContainer)
	if err != nil {
		return nil, errx.Validation("当前环境 Kustomize 清单无法渲染: " + err.Error())
	}
	currentTag := ""
	if curSum != nil && curSum.Image != "" {
		img := curSum.Image
		if at := strings.Index(img, "@"); at > 0 {
			img = img[:at]
		}
		if colon := strings.LastIndex(img, ":"); colon > strings.LastIndex(img, "/") {
			currentTag = img[colon+1:]
		}
	}

	var nextFiles map[string]string
	switch mode {
	case RollbackModeImageOnly:
		nextFiles, _, err = patchEnvAppImage(t, curSnap.files, targetImageTag, "")
		if err != nil {
			return nil, err
		}
	case RollbackModeFullDirectory:
		sha := strings.TrimSpace(targetCommitSHA)
		if sha == "" {
			return nil, errx.Validation("该历史部署记录未保存 Git Commit SHA，不支持整目录还原，请使用仅回滚镜像模式")
		}
		histSnap, herr := readEnvAppDir(ctx, t.client, t.project, t.dir, sha)
		if herr != nil {
			return nil, valuesGitError(herr)
		}
		nextFiles, _, err = patchEnvAppImage(t, histSnap.files, targetImageTag, "")
		if err != nil {
			return nil, err
		}
		if _, rerr := renderGate(nextFiles); rerr != nil {
			return nil, rerr
		}
	default:
		return nil, errx.Validation("mode 仅支持 image_only 或 full_directory")
	}

	actions := envAppCommitActions(t.dir, curSnap, nextFiles)
	dirPrefix := strings.TrimSuffix(t.dir, "/") + "/"
	changes := make([]RollbackFileChange, 0, len(actions))
	for _, a := range actions {
		relPath := strings.TrimPrefix(a.FilePath, dirPrefix)
		if relPath == "" || relPath == a.FilePath {
			relPath = path.Base(a.FilePath)
		}
		changes = append(changes, RollbackFileChange{
			Path:   relPath,
			Action: a.Action,
		})
	}
	diff := renderedDiff(t.dir+"/rendered.yaml", curSnap.files, nextFiles)

	return &RollbackPreviewResult{
		Mode:            mode,
		TargetImageTag:  targetImageTag,
		TargetCommitSHA: strings.TrimSpace(targetCommitSHA),
		CurrentImageTag: currentTag,
		ChangedFiles:    changes,
		RenderedDiff:    diff,
		HasChanges:      len(changes) > 0 || diff != "",
	}, nil
}

// PreviewRollback 计算指定部署记录在 image_only / full_directory 模式下的回滚预览（含 krusty Diff）。
func (s *DeploymentService) PreviewRollback(ctx context.Context, targetID, mode string) (*RollbackPreviewResult, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = RollbackModeImageOnly
	}
	if mode != RollbackModeImageOnly && mode != RollbackModeFullDirectory {
		return nil, errx.Validation("mode 仅支持 image_only 或 full_directory")
	}
	target, err := s.deploys.FindByID(ctx, targetID)
	if err != nil {
		if errors.Is(err, model.ErrDeploymentNotFound) {
			return nil, errx.NotFound("部署记录不存在")
		}
		return nil, err
	}
	if target.Status != model.DeploymentStatusSuccess {
		return nil, errx.Conflict("只能预览已成功上线的历史发布回滚（当前状态为 " + target.Status + "）")
	}
	if s.applicationSvc == nil {
		return nil, errx.ServiceUnavailable("应用服务未装配，无法生成回滚预览")
	}
	res, err := s.applicationSvc.PreviewRollbackManifests(ctx, target.ApplicationID, target.EnvironmentID, mode, target.ImageTag, target.GitCommitSHA)
	if err != nil {
		return nil, err
	}
	res.DeploymentID = target.ID
	return res, nil
}

// syncCrossRegistryImageIfNeeded 跨环境晋升时若源/目标镜像仓库不同且允许自动同步，调用注入的跨仓流式同步器。
func (s *DeploymentService) syncCrossRegistryImageIfNeeded(ctx context.Context, source *model.DeploymentRecord, targetEnv *model.Environment, autoSync *bool) (string, error) {
	if s.applicationSvc == nil {
		return source.ImageDigest, nil
	}
	if autoSync != nil && !*autoSync {
		return source.ImageDigest, nil
	}
	app, err := s.apps.FindByID(ctx, source.ApplicationID)
	if err != nil {
		return source.ImageDigest, nil
	}
	srcRepo, srcCred := s.applicationSvc.ResolveEnvRegistrySyncInfo(ctx, app, source.EnvironmentID)
	tgtRepo, tgtCred := s.applicationSvc.ResolveEnvRegistrySyncInfo(ctx, app, targetEnv.ID)
	if srcRepo == "" || tgtRepo == "" || sameImageRepository(srcRepo, tgtRepo) {
		return source.ImageDigest, nil
	}
	if s.crossRegistrySyncer == nil {
		return source.ImageDigest, nil
	}
	syncCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	skipTLS := (srcCred != nil && srcCred.InsecureSkipTLSVerify) || (tgtCred != nil && tgtCred.InsecureSkipTLSVerify)
	res, err := s.crossRegistrySyncer(syncCtx, CrossRegistrySyncRequest{
		SourceRef:          srcRepo + ":" + source.ImageTag,
		TargetRef:          tgtRepo + ":" + source.ImageTag,
		SourceCred:         srcCred,
		TargetCred:         tgtCred,
		InsecureSkipVerify: skipTLS,
	})
	if err != nil {
		return "", errx.ServiceUnavailableDetail("跨镜像仓库自动同步失败: ", err)
	}
	if wantDigest := strings.TrimSpace(source.ImageDigest); wantDigest != "" && res != nil {
		if gotSrcDigest := strings.TrimSpace(res.SourceDigest); gotSrcDigest != "" && gotSrcDigest != wantDigest {
			return "", errx.Conflict(fmt.Sprintf("源镜像 Digest 校验失败（镜像 Tag 可能已被覆盖篡改）：期望 %s，实际 %s", wantDigest, gotSrcDigest))
		}
	}
	if res != nil && strings.TrimSpace(res.TargetDigest) != "" {
		return strings.TrimSpace(res.TargetDigest), nil
	}
	return source.ImageDigest, nil
}
