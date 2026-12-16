package registry

import "testing"

// 期望值经独立工具交叉验证（openssl dgst -binary -sha256 -hmac + python hmac），
// 与华为云官方长期登录指令生成命令 printf "$AK" | openssl dgst -binary -sha256 -hmac "$SK" 同构
func TestSWRDockerLoginCredential(t *testing.T) {
	user, pass := SWRDockerLoginCredential("CN-North-4", "AK-test", "SK-test")
	if user != "cn-north-4@AK-test" {
		t.Fatalf("用户名应为 区域@AK，实际 %s", user)
	}
	if pass != "dd9f2cc0e7a8a3313488247a9537ef2c54f6e6724c094f6cd9d56205211e3ea9" {
		t.Fatalf("密码应为 hex(HMAC-SHA256(key=SK, msg=AK))，实际 %s", pass)
	}
}
