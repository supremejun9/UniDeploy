package k8s

import (
	"fmt"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// SanitizeKubeconfig 清洗 kubeconfig 的本地执行/文件引用面（P0 安全封堵）：
//   - users[].user.exec 由 kubeconfig 指定任意二进制在后端进程内执行（RCE）；
//   - tokenFile / client-certificate / client-key 文件路径可读取容器内敏感文件
//     （SECRET_ENCRYPT_KEY、JWT_SECRET 等，LFI）。
//
// 仅保留内联凭证（token、client-certificate-data/client-key-data、basic auth、
// auth-provider），清洗后再交给 client-go 解析。入库与使用两侧共用本入口，
// 存量库内的未清洗 kubeconfig 也在使用路径上被兜底清洗
func SanitizeKubeconfig(kubeconfig []byte) ([]byte, error) {
	cfg, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("kubeconfig 解析失败: %w", err)
	}
	for name, u := range cfg.AuthInfos {
		u.Exec = nil
		u.TokenFile = ""
		u.ClientCertificate = ""
		u.ClientKey = ""
		cfg.AuthInfos[name] = u
	}
	out, err := clientcmd.Write(*cfg)
	if err != nil {
		return nil, fmt.Errorf("kubeconfig 序列化失败: %w", err)
	}
	return out, nil
}

// RESTConfigFromCleanKubeconfig 清洗后构建 REST 配置；全平台唯一准入入口
func RESTConfigFromCleanKubeconfig(kubeconfig []byte) (*rest.Config, error) {
	clean, err := SanitizeKubeconfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	return clientcmd.RESTConfigFromKubeConfig(clean)
}
