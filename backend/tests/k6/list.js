// 应用/部署列表接口压测（带认证）：GET /api/v1/applications、GET /api/v1/deployments
// 鉴权方式与后端一致：会话凭证经登录 Set-Cookie 下发（HttpOnly），请求带 Cookie 头
// 运行示例：
//   BASE_URL=http://localhost:8080 TEST_USERNAME=admin TEST_PASSWORD=admin123 k6 run list.js
import http from 'k6/http';
import { check } from 'k6';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const USERNAME = __ENV.TEST_USERNAME || 'admin';
const PASSWORD = __ENV.TEST_PASSWORD || 'admin123';

export const options = {
  scenarios: {
    list: {
      executor: 'ramping-vus',
      startVUs: 1,
      stages: [
        { duration: '60s', target: 20 },
        { duration: '40s', target: 20 },
        { duration: '20s', target: 0 },
      ],
      gracefulRampDown: '10s',
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    http_req_duration: ['p(95)<500'],
  },
};

// setup 里只登录一次，避免压测期间反复打登录接口（该接口有限流）；
// 会话凭证经 HttpOnly Set-Cookie 下发（响应体不含 token），从响应 cookie 提取
export function setup() {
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
  return { token };
}

export default function (data) {
  const params = { headers: { Cookie: `unideploy_token=${data.token}` } };

  const apps = http.get(`${BASE_URL}/api/v1/applications`, params);
  check(apps, {
    '应用列表 状态码 200': (r) => r.status === 200,
    '应用列表 业务 code=0': (r) => {
      try {
        return r.json('code') === 0;
      } catch (e) {
        return false;
      }
    },
  });

  const deployments = http.get(`${BASE_URL}/api/v1/deployments?page=1&page_size=10`, params);
  check(deployments, {
    '部署列表 状态码 200': (r) => r.status === 200,
    '部署列表 业务 code=0': (r) => {
      try {
        return r.json('code') === 0;
      } catch (e) {
        return false;
      }
    },
  });
}
