package executors

import (
	"fmt"
	"regexp"
	"strings"
)

// varRefRe ${VAR} 占位符（变量名字母/数字/下划线）
var varRefRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandVars 严格变量替换（生产就绪第 19d 项）：引用了未定义变量立即失败，
// 不再静默保留 ${...} 进入镜像引用/通知消息——后者会在部署侧才以「镜像不存在」
// 等间接症状暴露，难以归因。可用变量来自：流水线全局变量 < 触发参数 < 上游节点
// 产出（后者覆盖前者，同名产出冲突由调度器在派发前拒绝）
func ExpandVars(s string, vars map[string]string) (string, error) {
	missing := make([]string, 0)
	out := varRefRe.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		if v, ok := vars[name]; ok {
			return v
		}
		for _, seen := range missing {
			if seen == name {
				return m
			}
		}
		missing = append(missing, name)
		return m
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("引用了未定义变量 ${%s}（可用变量由全局变量/触发参数/上游节点产出提供）",
			strings.Join(missing, "}, ${"))
	}
	return out, nil
}
