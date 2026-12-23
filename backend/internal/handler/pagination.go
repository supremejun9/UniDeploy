package handler

import (
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/unideploy/unideploy/pkg/errx"
)

// parsePagination 宽松解析分页参数（非整数回落默认值，边界兜底交由 repository 处理）。
func parsePagination(c *gin.Context, defaultPageSize int) (page, pageSize int) {
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil {
		page = 0
	}
	pageSize, err = strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(defaultPageSize)))
	if err != nil {
		pageSize = 0
	}
	return page, pageSize
}

// parsePaginationStrict 严格解析分页参数（非整数返回 400 参数校验错误）。
func parsePaginationStrict(c *gin.Context, defaultPageSize int) (page, pageSize int, err error) {
	page, err = strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil {
		return 0, 0, errx.Validation("page 必须为正整数")
	}
	pageSize, err = strconv.Atoi(c.DefaultQuery("page_size", strconv.Itoa(defaultPageSize)))
	if err != nil {
		return 0, 0, errx.Validation("page_size 必须为正整数")
	}
	return page, pageSize, nil
}
