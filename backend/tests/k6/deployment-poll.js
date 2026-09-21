// 部署状态轮询模拟压测：GET /api/v1/deployments/:id/status（无可用部署时退化为列表接口）
// 每个虚拟用户循环内 sleep(1s)，模拟前端 1 秒一次的轮询节奏，总时长 3 分钟
// 运行示例：
//   BASE_URL=http://localhost:8080 TEST_USERNAME=admin TEST_PASSWORD=admin123 \
//   [POLL_DEPLOYMENT_ID=<uuid>] [POLL_VUS=5] k6 run deployment-poll.js
import http from 'k6/http';
import { check, sleep } from 'k6';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const USERNAME = __ENV.TEST_USERNAME || 'admin';
const PASSWORD = __ENV.TEST_PASSWORD || 'admin123';
// 轮询并发数（虚拟用户数）
const POLL_VUS = Number(__ENV.POLL_VUS || 5);

export const options = {
  vus: POLL_VUS,
  duration: '3m',
  thresholds: {
    http_req_failed: ['rate<0.01'],
    http_req_duration: ['p(95)<500'],
  },
};

export function setup() {
  // 登录；会话凭证经 HttpOnly Set-Cookie 下发（响应体不含 token），从响应 cookie 提取
  const res = http.post(
    `${BASE_URL}/api/v1/login`,
    JSON.stringify({ username: USERNAME, password: PASSWORD }),
    { headers: { 'Content-Type': 'application/json' } }
  );
  let token = '';
  try {
    const arr = res.cookies['unideploy_token'];
    if (arr && arr.length > 0) token = arr[0].value;
  } catch (e) {
    token = '';
  }
  if (!token) {
    throw new Error(`登录失败，未下发会话 Cookie：HTTP ${res.status} ${res.body}`);
  }
  const params = { headers: { Cookie: `unideploy_token=${token}` } };

  // 优先使用指定的部署 ID；未指定时从部署列表取第一条
  let id = __ENV.POLL_DEPLOYMENT_ID || '';
  if (!id) {
    const list = http.get(`${BASE_URL}/api/v1/deployments?page=1&page_size=1`, params);
    try {
      const items = list.json('data.items') || [];
      if (items.length > 0 && items[0].id) {
        id = items[0].id;
      }
    } catch (e) {
      // 解析失败按无部署处理
    }
  }

  // 无任何部署记录时退化为轮询列表接口，保证脚本仍可运行
  return { token, deploymentID: id };
}

export default function (data) {
  const params = { headers: { Cookie: `unideploy_token=${data.token}` } };

  let res;
  if (data.deploymentID) {
    res = http.get(`${BASE_URL}/api/v1/deployments/${data.deploymentID}/status`, params);
  } else {
    res = http.get(`${BASE_URL}/api/v1/deployments?page=1&page_size=10`, params);
  }

  check(res, {
    '轮询请求 状态码 200': (r) => r.status === 200,
    '轮询请求 业务 code=0': (r) => {
      try {
        return r.json('code') === 0;
      } catch (e) {
        return false;
      }
    },
  });

  // 模拟前端 1s 一次的轮询间隔
  sleep(1);
}
