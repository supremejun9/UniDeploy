// Package migrations 内嵌全部 SQL 迁移脚本。
// 运行时镜像只含编译产物（不含源码目录），go:embed 让二进制与其对应的
// schema 版本严格配套，执行器无需依赖容器内文件布局。
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
