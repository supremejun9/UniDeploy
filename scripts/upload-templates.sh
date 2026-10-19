#!/usr/bin/env bash
# 把 templates-seed/ 下 4 套通用模板上传到 GitLab 模板仓（repository/commits API，单次原子提交）。
# 用法：
#   GITLAB_URL=https://gitlab.example.com \
#   GITLAB_PROJECT=devops/deploy-templates \
#   GITLAB_TOKEN=glpat-xxx \
#   GITLAB_BRANCH=main \
#   ./scripts/upload-templates.sh
# 环境变量缺省时从 .env.deploy-templates（如有）读取。
set -euo pipefail
cd "$(dirname "$0")/.."

[ -f .env.deploy-templates ] && set -a && source .env.deploy-templates && set +a

: "${GITLAB_URL:?请设置 GITLAB_URL（GitLab 实例地址）}"
: "${GITLAB_PROJECT:?请设置 GITLAB_PROJECT（如 devops/deploy-templates）}"
: "${GITLAB_TOKEN:?请设置 GITLAB_TOKEN}"
GITLAB_BRANCH="${GITLAB_BRANCH:-main}"

commit_api="$GITLAB_URL/api/v4/projects/$(python3 -c "import urllib.parse,sys;print(urllib.parse.quote(sys.argv[1],safe=''))" "$GITLAB_PROJECT")/repository/commits"

# 生成 actions：先探测文件是否存在，选 create 或 update（GitLab API 无 upsert）
actions=$(python3 - "$GITLAB_BRANCH" <<'PY'
import base64, json, os, subprocess, sys, urllib.parse

branch = sys.argv[1]
url = os.environ["GITLAB_URL"].rstrip("/")
project = urllib.parse.quote(os.environ["GITLAB_PROJECT"], safe="")
token = os.environ["GITLAB_TOKEN"]
names = ["java-springboot", "go-generic", "node-generic", "generic"]
files = ["Chart.yaml", "values.yaml", "templates/_helpers.tpl",
         "templates/deployment.yaml", "templates/service.yaml", "templates/ingress.yaml"]
actions = []
for name in names:
    for rel in files:
        path = f"templates-seed/{name}/{rel}"
        with open(path, "rb") as f:
            content = base64.b64encode(f.read()).decode()
        remote = f"templates/{name}/{rel}"
        # HEAD raw 文件：200 视为已存在 → update；404 → create
        raw = f"{url}/api/v4/projects/{project}/repository/files/{urllib.parse.quote(remote, safe='')}/raw?ref={urllib.parse.quote(branch, safe='')}"
        code = subprocess.run(
            ["curl", "-s", "-o", "/dev/null", "-w", "%{http_code}", "-I",
             "-H", f"PRIVATE-TOKEN: {token}", raw],
            capture_output=True, text=True).stdout.strip()
        actions.append({
            "action": "update" if code == "200" else "create",
            "file_path": remote,
            "encoding": "base64",
            "content": content,
        })
print(json.dumps({"branch": branch, "commit_message": "chore: sync generic helm templates (java-springboot/go-generic/node-generic/generic)",
                  "actions": actions}))
PY
)

status=$(printf '%s' "$actions" | curl -sS -o /tmp/upload-templates-resp.json -w '%{http_code}' \
  -X POST "$commit_api" \
  -H "PRIVATE-TOKEN: $GITLAB_TOKEN" \
  -H "Content-Type: application/json" \
  -d @-)

if [ "$status" = "201" ]; then
  echo "上传成功：$(python3 -c "import json;d=json.load(open('/tmp/upload-templates-resp.json'));print(d.get('short_id') or d.get('id',''))") -> $GITLAB_PROJECT@$GITLAB_BRANCH"
elif [ "$status" = "400" ] && grep -q "branch" /tmp/upload-templates-resp.json 2>/dev/null; then
  echo "分支 $GITLAB_BRANCH 不存在，请先在 GitLab 上创建"
  exit 1
else
  echo "上传失败（HTTP ${status}）："
  cat /tmp/upload-templates-resp.json
  exit 1
fi
