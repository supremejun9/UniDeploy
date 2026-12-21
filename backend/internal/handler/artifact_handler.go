package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/unideploy/unideploy/internal/metrics"
	"github.com/unideploy/unideploy/internal/middleware"
	_ "github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/service"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
)

type ArtifactHandler struct {
	svc *service.ArtifactService
}

func NewArtifactHandler(svc *service.ArtifactService) *ArtifactHandler {
	return &ArtifactHandler{svc: svc}
}

// ListRepositories
//
//	@Summary		制品仓库列表
//	@Tags			制品库
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	response.Envelope{data=[]model.ArtifactRepository}	"成功"
//	@Failure		403	{object}	response.ErrorEnvelope	"缺少权限"
//	@Router			/api/v1/artifact-repositories [get]
func (h *ArtifactHandler) ListRepositories(c *gin.Context) {
	repos, err := h.svc.ListRepositories(c.Request.Context())
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, repos)
}

type CreateArtifactRepoRequest struct {
	Name        string `json:"name" binding:"required" example:"release-packages"`
	Description string `json:"description" example:"发布制品仓库"`
	StoragePath string `json:"storage_path" example:"release-packages"`
}

// CreateRepository
//
//	@Summary		创建制品仓库
//	@Description	创建制品仓库（本地文件系统存储；OSS 为预留扩展）
//	@Tags			制品库
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			request	body		CreateArtifactRepoRequest							true	"仓库信息"
//	@Success		201		{object}	response.Envelope{data=model.ArtifactRepository}	"创建成功"
//	@Failure		400		{object}	response.ErrorEnvelope	"参数校验失败"
//	@Failure		409		{object}	response.ErrorEnvelope	"仓库名称已存在"
//	@Router			/api/v1/artifact-repositories [post]
func (h *ArtifactHandler) CreateRepository(c *gin.Context) {
	var req CreateArtifactRepoRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Fail(c, errx.Validation("参数校验失败: "+err.Error()))
		return
	}
	user := middleware.GetUser(c)
	repo, err := h.svc.CreateRepository(c.Request.Context(), service.CreateArtifactRepoInput{
		Name:        req.Name,
		Description: req.Description,
		StoragePath: req.StoragePath,
	}, user.Username)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, repo)
}

// DeleteRepository
//
//	@Summary		删除制品仓库
//	@Description	删除仓库及其全部制品（含物理文件），不可恢复
//	@Tags			制品库
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string				true	"仓库 ID（UUID）"
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"仓库不存在"
//	@Router			/api/v1/artifact-repositories/{id} [delete]
func artifactActorFromContext(c *gin.Context) service.ArtifactActor {
	user := middleware.GetUser(c)
	return service.ArtifactActor{UserID: user.ID, IsAdmin: user.IsAdmin()}
}

func (h *ArtifactHandler) DeleteRepository(c *gin.Context) {
	if err := h.svc.DeleteRepositoryForActor(c.Request.Context(), c.Param("id"), artifactActorFromContext(c)); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}

// ListArtifacts
//
//	@Summary		制品列表
//	@Description	分页返回仓库内制品，支持按文件名/版本模糊搜索与关联应用过滤
//	@Tags			制品库
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string								true	"仓库 ID（UUID）"
//	@Param			search	query		string								false	"文件名/版本模糊搜索"
//	@Param			application_id	query	string							false	"关联应用过滤"
//	@Param			page	query		int									false	"页码"	default(1)
//	@Param			page_size	query	int								false	"每页数量（默认 20，上限 100）"	default(20)
//	@Success		200		{object}	response.Envelope{data=github_com_unideploy_unideploy_internal_repository.ArtifactPage}	"成功"
//	@Failure		404		{object}	response.ErrorEnvelope	"仓库不存在"
//	@Router			/api/v1/artifact-repositories/{id}/artifacts [get]
func (h *ArtifactHandler) ListArtifacts(c *gin.Context) {
	var page, pageSize int
	var err error
	if page, err = strconv.Atoi(c.DefaultQuery("page", "1")); err != nil {
		response.Fail(c, errx.Validation("page 必须为正整数"))
		return
	}
	if pageSize, err = strconv.Atoi(c.DefaultQuery("page_size", "20")); err != nil {
		response.Fail(c, errx.Validation("page_size 必须为正整数"))
		return
	}
	result, err := h.svc.ListArtifactsForActor(c.Request.Context(), c.Param("id"), c.Query("search"), c.Query("application_id"), page, pageSize, artifactActorFromContext(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Upload
//
//	@Summary		上传制品
//	@Description	multipart 上传制品文件（fields: file 必填；version；application_id 可选关联应用）
//	@Tags			制品库
//	@Accept			multipart/form-data
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id				path		string											true	"仓库 ID（UUID）"
//	@Param			file			formData	file											true	"制品文件"
//	@Param			version			formData	string											false	"版本号"
//	@Param			application_id	formData	string											false	"关联应用 ID（UUID）"
//	@Success		201				{object}	response.Envelope{data=model.Artifact}			"上传成功"
//	@Failure		400				{object}	response.ErrorEnvelope	"缺少文件或参数不合法"
//	@Failure		404				{object}	response.ErrorEnvelope	"仓库不存在"
//	@Router			/api/v1/artifact-repositories/{id}/artifacts [post]
func (h *ArtifactHandler) Upload(c *gin.Context) {
	// 双层大小限制：请求体硬截断 + 文件大小前置校验（防打满磁盘）
	limit := service.MaxUploadBytes()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit+(1<<20)) // 预留 multipart 编码开销
	fileHeader, err := c.FormFile("file")
	if err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			response.Fail(c, errx.New(41301, fmt.Sprintf("上传超过大小上限（%d MB）", limit>>20), http.StatusRequestEntityTooLarge))
			return
		}
		response.Fail(c, errx.Validation("缺少制品文件（field: file）"))
		return
	}
	if fileHeader.Size > limit {
		response.Fail(c, errx.New(41301, fmt.Sprintf("制品超过大小上限（%d MB）", limit>>20), http.StatusRequestEntityTooLarge))
		return
	}
	f, err := fileHeader.Open()
	if err != nil {
		response.Fail(c, errx.Validation("读取上传文件失败"))
		return
	}
	defer f.Close()
	user := middleware.GetUser(c)
	artifact, err := h.svc.UploadForActor(c.Request.Context(), c.Param("id"), service.UploadArtifactInput{
		FileName:      fileHeader.Filename,
		Version:       c.PostForm("version"),
		ContentType:   fileHeader.Header.Get("Content-Type"),
		ApplicationID: c.PostForm("application_id"),
		Reader:        f,
		Overwrite:     c.PostForm("overwrite") == "true",
	}, user.Username, artifactActorFromContext(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.Created(c, artifact)
}

// Download
//
//	@Summary		下载制品
//	@Description	流式下载制品文件（带 Content-Disposition 与 SHA256 头）
//	@Tags			制品库
//	@Produce		application/octet-stream
//	@Security		BearerAuth
//	@Param			id	path	string	true	"制品 ID（UUID）"
//	@Success		200	{file}	file	"制品内容"
//	@Failure		404	{object}	response.ErrorEnvelope	"制品不存在"
//	@Router			/api/v1/artifacts/{id}/download [get]
func (h *ArtifactHandler) Download(c *gin.Context) {
	artifact, reader, err := h.svc.DownloadForActor(c.Request.Context(), c.Param("id"), artifactActorFromContext(c))
	if err != nil {
		response.Fail(c, err)
		return
	}
	defer reader.Close()
	if artifact.ContentType == "" {
		artifact.ContentType = "application/octet-stream"
	}
	contentLength := artifact.Size
	if contentLength <= 0 {
		contentLength = -1 // 未知大小
	}
	// 流式校验：边发边算 SHA-256，读尽时比对登记值（19c）。损坏只能在流结束
	// 发现，已发送字节无法撤回——响应头 X-Artifact-Sha256 供客户端自行校验
	var body io.Reader = reader
	if artifact.SHA256 != "" {
		body = newVerifyingReader(reader, artifact.ID, artifact.SHA256)
	}
	c.DataFromReader(http.StatusOK, contentLength, artifact.ContentType, body, map[string]string{
		"Content-Disposition": fmt.Sprintf(`attachment; filename="%s"`, sanitizeFilename(artifact.FileName)),
		"X-Artifact-Sha256":   artifact.SHA256,
		"X-Artifact-Version":  artifact.Version,
	})
}

// verifyingReader 下载流完整性校验：每次 Read 累计 SHA-256，EOF 时与登记值比对。
// 不匹配记错误日志 + 指标（制品需隔离排查）；不改变发送结果——语义诚实：
// 流结束才知道不匹配，不能宣称提前阻止所有损坏下载
type verifyingReader struct {
	r        io.Reader
	h        hash.Hash
	id       string
	expected string
	verified bool
}

func newVerifyingReader(r io.Reader, id, expected string) *verifyingReader {
	return &verifyingReader{r: r, h: sha256.New(), id: id, expected: expected}
}

func (v *verifyingReader) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	if n > 0 {
		_, _ = v.h.Write(p[:n])
	}
	if err == io.EOF {
		v.verify()
	}
	return n, err
}

func (v *verifyingReader) Close() error {
	if closer, ok := v.r.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (v *verifyingReader) verify() {
	if v.verified {
		return
	}
	v.verified = true
	actual := hex.EncodeToString(v.h.Sum(nil))
	if strings.EqualFold(actual, v.expected) {
		return
	}
	metrics.IncArtifactDownloadCorruption()
	logger.L.Error("制品下载内容 SHA-256 校验失败，已发送内容无法撤回",
		zap.String("artifact_id", v.id),
		zap.String("expected", v.expected),
		zap.String("actual", actual))
}

func sanitizeFilename(name string) string {
	r := strings.NewReplacer("\"", "", "\r", "", "\n", "")
	return r.Replace(name)
}

// Delete
//
//	@Summary		删除制品
//	@Description	删除制品记录与物理文件，不可恢复
//	@Tags			制品库
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id	path		string				true	"制品 ID（UUID）"
//	@Success		200	{object}	response.Envelope	"成功"
//	@Failure		404	{object}	response.ErrorEnvelope	"制品不存在"
//	@Router			/api/v1/artifacts/{id} [delete]
func (h *ArtifactHandler) Delete(c *gin.Context) {
	if err := h.svc.DeleteForActor(c.Request.Context(), c.Param("id"), artifactActorFromContext(c)); err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, nil)
}
