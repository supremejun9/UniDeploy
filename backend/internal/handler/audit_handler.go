package handler

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/unideploy/unideploy/internal/middleware"
	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/internal/repository"
	"github.com/unideploy/unideploy/pkg/errx"
	"github.com/unideploy/unideploy/pkg/logger"
	"github.com/unideploy/unideploy/pkg/response"
	"go.uber.org/zap"
)

// AuditHandler 审计日志查询与导出（settings:view 及以上权限）
type AuditHandler struct {
	repo *repository.AuditRepository
}

func NewAuditHandler(repo *repository.AuditRepository) *AuditHandler {
	return &AuditHandler{repo: repo}
}

// List
//
//	@Summary		审计日志列表
//	@Description	分页查询操作审计日志，支持操作人/动作/资源类型/时间范围筛选
//	@Tags			审计日志
//	@Produce		json
//	@Security		BearerAuth
//	@Param			actor			query	string	false	"操作人用户名"
//	@Param			action			query	string	false	"动作（如 deployment.rollback）"
//	@Param			resource_type	query	string	false	"资源类型（deployment/approval/environment/user/role/setting）"
//	@Param			start_time		query	string	false	"开始时间（RFC3339）"
//	@Param			end_time		query	string	false	"结束时间（RFC3339）"
//	@Param			page			query	int		false	"页码（默认 1）"
//	@Param			page_size		query	int		false	"每页条数（默认 20，最大 200）"
//	@Success		200				{object}	response.Envelope{data=repository.AuditListResult}	"成功"
//	@Router			/api/v1/audit-logs [get]
func (h *AuditHandler) List(c *gin.Context) {
	filter := repository.AuditListFilter{
		Actor:        c.Query("actor"),
		Action:       c.Query("action"),
		ResourceType: c.Query("resource_type"),
	}
	var err error
	if filter.StartTime, err = parseAuditTime(c, "start_time"); err != nil {
		response.Fail(c, err)
		return
	}
	if filter.EndTime, err = parseAuditTime(c, "end_time"); err != nil {
		response.Fail(c, err)
		return
	}
	if filter.Page, err = strconv.Atoi(c.DefaultQuery("page", "1")); err != nil {
		response.Fail(c, errx.Validation("page 必须为正整数"))
		return
	}
	if filter.PageSize, err = strconv.Atoi(c.DefaultQuery("page_size", "20")); err != nil {
		response.Fail(c, errx.Validation("page_size 必须为正整数"))
		return
	}
	result, err := h.repo.List(c.Request.Context(), filter)
	if err != nil {
		response.Fail(c, err)
		return
	}
	response.OK(c, result)
}

// Export
//
//	@Summary		导出审计日志（CSV）
//	@Description	按时间倒序流式导出审计日志 CSV（键集游标分批查询，供合规存档）
//	@Tags			审计日志
//	@Produce		text/csv
//	@Security		BearerAuth
//	@Success		200	{string}	string	"CSV 文件"
//	@Router			/api/v1/audit-logs/export [get]
func (h *AuditHandler) Export(c *gin.Context) {
	// R14 流式导出：csv.Writer + 每批 500 条的键集游标查询直接写响应，
	// 不再一次性载入最多 10 万行（内存峰值与首字节延迟均大幅下降）
	const batchSize = 500
	filename := "audit-logs-" + time.Now().Format("20060102150405") + ".csv"
	c.Header("Content-Disposition", "attachment; filename="+filename)
	c.Header("Content-Type", "text/csv; charset=utf8")
	c.Status(http.StatusOK)

	w := csv.NewWriter(c.Writer)
	_ = w.Write([]string{"time", "actor", "role", "action", "resource_type", "resource_id", "ip", "request_id", "status_code"})

	rows := 0
	var cursor *time.Time
	cursorID := ""
	for {
		batch, err := h.repo.ExportBatch(c.Request.Context(), cursor, cursorID, batchSize)
		if err != nil {
			// 响应头已发出，无法改为错误码；中断并留痕（CSV 缺尾即导出失败信号）
			logger.L.Error("审计导出分批查询失败", zap.Int("written", rows), zap.Error(err))
			break
		}
		for i := range batch {
			l := &batch[i]
			status := ""
			if l.StatusCode != nil {
				status = strconv.Itoa(*l.StatusCode)
			}
			_ = w.Write([]string{
				l.CreatedAt.Format(time.RFC3339),
				csvEscape(l.ActorUsername),
				csvEscape(l.ActorRole),
				csvEscape(l.Action),
				csvEscape(l.ResourceType),
				csvEscape(l.ResourceID),
				csvEscape(l.IP),
				csvEscape(l.RequestID),
				status,
			})
			rows++
		}
		w.Flush()
		if len(batch) < batchSize {
			break
		}
		last := batch[len(batch)-1]
		cursor = &last.CreatedAt
		cursorID = last.ID
	}
	// R06 审计导出自审：导出行为本身落审计（含行数；当前导出为全量，无筛选条件）
	h.writeExportAudit(c, rows)
}

// writeExportAudit 异步写导出自审记录（审计写入失败不影响已开始的 CSV 响应）
func (h *AuditHandler) writeExportAudit(c *gin.Context, rows int) {
	user := middleware.GetUser(c)
	entry := &model.AuditLog{
		Action:       "export",
		ResourceType: "audit",
		Detail:       model.JSONValue{"rows": rows},
		IP:           c.ClientIP(),
		RequestID:    c.GetString("request_id"),
	}
	if user.ID != "" {
		id := user.ID
		entry.ActorID = &id
		entry.ActorUsername = user.Username
		entry.ActorRole = user.Role
	} else {
		entry.ActorUsername = "anonymous"
	}
	go func(entry *model.AuditLog) {
		defer func() {
			if r := recover(); r != nil {
				logger.L.Error("导出审计写入 panic", zap.Any("panic", r))
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.repo.Create(ctx, entry); err != nil {
			logger.L.Error("导出审计写入失败", zap.String("actor", entry.ActorUsername), zap.Error(err))
		}
	}(entry)
}

func csvEscape(s string) string {
	if s == "" {
		return ""
	}
	needsQuote := false
	for _, r := range s {
		if r == ',' || r == '"' || r == '\n' || r == '\r' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return s
	}
	escaped := ""
	for _, r := range s {
		if r == '"' {
			escaped += "\"\""
		} else {
			escaped += string(r)
		}
	}
	return fmt.Sprintf("\"%s\"", escaped)
}

func parseAuditTime(c *gin.Context, key string) (*time.Time, error) {
	raw := c.Query(key)
	if raw == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, errx.Validation(key + " 必须为 RFC3339 格式（如 2026-01-02T15:04:05Z）")
	}
	return &parsed, nil
}
