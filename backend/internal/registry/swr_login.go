package registry

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// SWRDockerLoginCredential 华为云 SWR docker 登录凭证派生（官方长期登录指令规则）：
// 用户名 = 区域项目名@AK，密码 = hex(HMAC-SHA256(key=SK, msg=AK))。
// SWR 不接受裸 AK/SK 作为 docker login 凭证（与 IAM API 认证不同源），
// 直接 Base64 AK:SK 会 401，导致构建推送与 Pod 拉取全部失败
func SWRDockerLoginCredential(region, accessKey, secretKey string) (string, string) {
	mac := hmac.New(sha256.New, []byte(secretKey))
	mac.Write([]byte(accessKey))
	return strings.ToLower(strings.TrimSpace(region)) + "@" + accessKey, hex.EncodeToString(mac.Sum(nil))
}
