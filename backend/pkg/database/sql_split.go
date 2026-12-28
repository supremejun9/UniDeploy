package database

import "strings"

// splitSQLStatements 词法级切分 PostgreSQL 多语句脚本，供非事务路径逐语句执行。
//
// 与 strings.Split(s, ";") 的差异：只有处于语句边界的分号才切分——
//   - 单引号字符串（含 ” 转义）
//   - 双引号标识符（含 "" 转义）
//   - -- 单行注释与 /* ... */ 块注释（支持嵌套，PostgreSQL 行为）
//   - $$...$$ 与 $tag$...$tag$ dollar-quoted 块（函数体等）
//
// 内部的分号一律不切。语句内容（含注释）原样保留，仅去掉分号与首尾空白；
// 全部字节仍可由 strings.Join(stmts, ";") + 边界空白还原，不做任何转写。
func splitSQLStatements(sql string) []string {
	var stmts []string
	var buf strings.Builder
	flush := func() {
		s := strings.TrimSpace(buf.String())
		buf.Reset()
		if s != "" {
			stmts = append(stmts, s)
		}
	}
	i, n := 0, len(sql)
	for i < n {
		c := sql[i]
		switch {
		case c == '\'':
			// 单引号字符串：'' 为字面引号转义（standard_conforming_strings 下无反斜杠转义）
			buf.WriteByte(c)
			i++
			for i < n {
				if sql[i] != '\'' {
					buf.WriteByte(sql[i])
					i++
					continue
				}
				buf.WriteByte('\'')
				i++
				if i < n && sql[i] == '\'' {
					buf.WriteByte('\'')
					i++
					continue
				}
				break
			}
		case c == '"':
			// 双引号标识符："" 为字面引号转义
			buf.WriteByte(c)
			i++
			for i < n {
				if sql[i] != '"' {
					buf.WriteByte(sql[i])
					i++
					continue
				}
				buf.WriteByte('"')
				i++
				if i < n && sql[i] == '"' {
					buf.WriteByte('"')
					i++
					continue
				}
				break
			}
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				buf.WriteByte(sql[i])
				i++
			}
		case c == '/' && i+1 < n && sql[i+1] == '*':
			depth := 1
			buf.WriteString("/*")
			i += 2
			for i < n && depth > 0 {
				if sql[i] == '/' && i+1 < n && sql[i+1] == '*' {
					depth++
					buf.WriteString("/*")
					i += 2
				} else if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					depth--
					buf.WriteString("*/")
					i += 2
				} else {
					buf.WriteByte(sql[i])
					i++
				}
			}
		case c == '$':
			if tag, open, ok := dollarQuoteTag(sql, i); ok {
				if close := strings.Index(sql[open:], "$"+tag+"$"); close >= 0 {
					end := open + close + len(tag) + 2
					buf.WriteString(sql[i:end])
					i = end
					continue
				}
				// 未闭合的 dollar quote：剩余内容整体作为一条语句（服务器端会报错，
				// 与原始单条 Exec 的行为一致，本地切分不再吞掉尾部）
				buf.WriteString(sql[i:])
				i = n
				continue
			}
			buf.WriteByte(c)
			i++
		case c == ';':
			flush()
			i++
		default:
			buf.WriteByte(c)
			i++
		}
	}
	flush()
	return stmts
}

// dollarQuoteTag 判断 sql[at:] 是否为一个 dollar-quote 开标签（$$ / $tag$）。
// 返回 tag 与开标签结束位置（首字符之后的下标）。$1 等参数占位、$tag 后无闭合 $
// 均不算开标签。
func dollarQuoteTag(sql string, at int) (tag string, open int, ok bool) {
	if at >= len(sql) || sql[at] != '$' {
		return "", 0, false
	}
	j := at + 1
	for j < len(sql) && sql[j] != '$' {
		c := sql[j]
		valid := c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(j > at+1 && c >= '0' && c <= '9')
		if !valid {
			return "", 0, false
		}
		j++
	}
	if j >= len(sql) {
		return "", 0, false
	}
	return sql[at+1 : j], j + 1, true
}
