// Package reencrypt 提供敏感字段加密密钥轮换的重加密迁移：
// 用旧密钥（OLD_ENCRYPT_KEY）逐行解密，再用新密钥（NEW_ENCRYPT_KEY）加密回写。
// 密文格式与算法不变（仍为 pkg/crypto 的 enc:v1: AES-GCM），仅替换密钥；
// 覆盖 environments.k8s_kubeconfig/argocd_token、registry_credentials.secret、
// system_settings JSONB 内的加密字段。单行失败即中止并报告行 ID，
// 全量写回在单个事务内提交（要么全部成功，要么库保持原状）。
package reencrypt

import (
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/unideploy/unideploy/internal/model"
	"github.com/unideploy/unideploy/pkg/crypto"
)

// pendingRow 一条待回写记录：先在旧密钥阶段解密出明文，待新密钥就绪后整体加密
type pendingRow struct {
	table  string
	id     string
	column string
	plain  string
	// isJSON 为 true 时表示 system_settings 整值（JSONB 树已解密重编），column 恒为 "value"
	isJSON bool
	json   map[string]any
	// encPaths 记录解密阶段发现为密文的字段路径：阶段二仅对这些路径回加密，
	// 原本明文的普通字段保持明文（不扩大加密范围）
	encPaths map[string]bool
}

// Run 执行全量重加密。dryRun=true 时只校验旧密钥可解密性，不做任何写库。
// 返回处理的记录行数（三表合计）。任一行解密失败立即返回错误（含行 ID），
// 此时不写任何数据；写回阶段在事务中执行，失败自动回滚。
func Run(db *gorm.DB, oldKey, newKey string, dryRun bool) (int, error) {
	if strings.TrimSpace(oldKey) == "" || strings.TrimSpace(newKey) == "" {
		return 0, errors.New("OLD_ENCRYPT_KEY 与 NEW_ENCRYPT_KEY 均必填")
	}
	// 阶段一：旧密钥解密并收集明文（Scan 不触发模型 AfterFind 钩子，读到的是原始密文）
	if err := crypto.Init(oldKey); err != nil {
		return 0, fmt.Errorf("旧密钥非法: %w", err)
	}

	var rows []pendingRow
	// count 按记录行统计（环境/凭证/设置各 1 行；环境行含两个加密字段也只算 1 行）
	processed := 0

	var envs []struct {
		ID            string
		K8sKubeconfig string `gorm:"column:k8s_kubeconfig"`
		ArgoCDToken   string `gorm:"column:argocd_token"`
	}
	if err := db.Table("environments").Select("id", "k8s_kubeconfig", "argocd_token").Scan(&envs).Error; err != nil {
		return 0, fmt.Errorf("读取 environments 失败: %w", err)
	}
	processed += len(envs)
	for _, e := range envs {
		for col, val := range map[string]string{"k8s_kubeconfig": e.K8sKubeconfig, "argocd_token": e.ArgoCDToken} {
			plain, err := decryptField(val)
			if err != nil {
				return 0, fmt.Errorf("environment %s 字段 %s 解密失败: %w", e.ID, col, err)
			}
			rows = append(rows, pendingRow{table: "environments", id: e.ID, column: col, plain: plain})
		}
	}

	var creds []struct {
		ID     string
		Secret string
	}
	if err := db.Table("registry_credentials").Select("id", "secret").Scan(&creds).Error; err != nil {
		return 0, fmt.Errorf("读取 registry_credentials 失败: %w", err)
	}
	processed += len(creds)
	for _, c := range creds {
		plain, err := decryptField(c.Secret)
		if err != nil {
			return 0, fmt.Errorf("registry_credential %s 字段 secret 解密失败: %w", c.ID, err)
		}
		rows = append(rows, pendingRow{table: "registry_credentials", id: c.ID, column: "secret", plain: plain})
	}

	var settings []struct {
		Key   string
		Value model.JSONValue `gorm:"column:value"`
	}
	if err := db.Table("system_settings").Select("key", "value").Scan(&settings).Error; err != nil {
		return 0, fmt.Errorf("读取 system_settings 失败: %w", err)
	}
	processed += len(settings)
	for _, s := range settings {
		plainTree, encPaths, err := decryptJSON(map[string]any(s.Value), s.Key, "")
		if err != nil {
			return 0, err
		}
		rows = append(rows, pendingRow{table: "system_settings", id: s.Key, column: "value", isJSON: true, json: plainTree, encPaths: encPaths})
	}

	// 阶段二：新密钥加密全部明文（校验新密钥合法性，非法即中止且未写库）
	if err := crypto.Init(newKey); err != nil {
		return 0, fmt.Errorf("新密钥非法: %w", err)
	}
	for i := range rows {
		r := &rows[i]
		if r.isJSON {
			cipherTree, err := encryptJSON(r.json, r.id, "", r.encPaths)
			if err != nil {
				return 0, err
			}
			r.json = cipherTree
			continue
		}
		cipher, err := crypto.EncryptIfPlain(r.plain)
		if err != nil {
			return 0, fmt.Errorf("%s %s 加密失败: %w", r.table, r.id, err)
		}
		r.plain = cipher
	}

	if dryRun {
		return processed, nil
	}

	// 阶段三：单事务回写（Table+Update 不触发模型 BeforeUpdate 钩子，避免二次加密）
	if err := db.Transaction(func(tx *gorm.DB) error {
		for _, r := range rows {
			var err error
			if r.isJSON {
				err = tx.Table(r.table).Where("key = ?", r.id).Update("value", model.JSONValue(r.json)).Error
			} else {
				err = tx.Table(r.table).Where("id = ?", r.id).Update(r.column, r.plain).Error
			}
			if err != nil {
				return fmt.Errorf("回写 %s %s 失败: %w", r.table, r.id, err)
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return processed, nil
}

// decryptField 单标量字段解密：空串原样跳过，非密文（历史明文）原样保留，
// 由阶段二统一用新密钥补加密（与模型 EncryptIfPlain/DecryptIfEncrypted 语义一致）
func decryptField(val string) (string, error) {
	if val == "" {
		return "", nil
	}
	return crypto.DecryptIfEncrypted(val)
}

// decryptJSON 递归解密 JSONB 树中所有 enc:v1: 前缀字符串（旧密钥阶段），
// 返回解密后的树与被解密字段的路径集合，失败时报错带 setting key 与字段路径
func decryptJSON(v any, key, path string) (map[string]any, map[string]bool, error) {
	encPaths := map[string]bool{}
	out, err := walkJSON(v, key, path, nil, encPaths, true)
	if err != nil {
		return nil, nil, err
	}
	tree, ok := out.(map[string]any)
	if !ok {
		return map[string]any{}, encPaths, nil
	}
	return tree, encPaths, nil
}

// encryptJSON 递归加密 JSONB 树：仅 encPaths 中记录的（原为密文的）路径用新密钥加密，
// 其余字段原样保留
func encryptJSON(v any, key, path string, encPaths map[string]bool) (map[string]any, error) {
	out, err := walkJSON(v, key, path, crypto.EncryptIfPlain, encPaths, false)
	if err != nil {
		return nil, err
	}
	tree, ok := out.(map[string]any)
	if !ok {
		return map[string]any{}, nil
	}
	return tree, nil
}

// walkJSON 深拷贝式遍历 JSON 值：
//   - 解密阶段（decryptMode=true）：密文字符串用旧密钥解密并记录路径，明文原样保留
//   - 加密阶段（decryptMode=false）：仅 encPaths 命中的路径应用转换函数（新密钥加密）
func walkJSON(v any, key, path string, convert func(string) (string, error), encPaths map[string]bool, decryptMode bool) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			converted, err := walkJSON(vv, key, childPath(path, k), convert, encPaths, decryptMode)
			if err != nil {
				return nil, err
			}
			out[k] = converted
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			converted, err := walkJSON(vv, key, fmt.Sprintf("%s[%d]", path, i), convert, encPaths, decryptMode)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	case string:
		if decryptMode {
			if !crypto.IsEncrypted(t) {
				return t, nil
			}
			plain, err := crypto.Decrypt(t)
			if err != nil {
				return nil, fmt.Errorf("system_setting %s 字段 %s 解密失败: %w", key, path, err)
			}
			encPaths[path] = true
			return plain, nil
		}
		if len(encPaths) > 0 && !encPaths[path] {
			return t, nil
		}
		converted, err := convert(t)
		if err != nil {
			return nil, fmt.Errorf("system_setting %s 字段 %s 加密失败: %w", key, path, err)
		}
		return converted, nil
	default:
		return v, nil
	}
}

func childPath(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}
