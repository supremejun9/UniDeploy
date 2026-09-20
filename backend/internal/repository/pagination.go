package repository

// ClampPage 分页页码收敛（R14，各 repository List 复用）：小于 1 归 1，
// 超过 10000 截断到 10000——避免超大 Offset 的深分页拖垮数据库
func ClampPage(page int) int {
	if page < 1 {
		return 1
	}
	if page > 10000 {
		return 10000
	}
	return page
}

// ClampPageSize 每页条数收敛（各 repository 复用）：小于 1 或超过上限时取默认值
func ClampPageSize(pageSize int, def int, max int) int {
	if pageSize < 1 || pageSize > max {
		return def
	}
	return pageSize
}
