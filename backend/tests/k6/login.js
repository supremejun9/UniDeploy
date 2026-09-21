// 登录接口压测：POST /api/v1/login
// 运行示例：
//   BASE_URL=http://localhost:8080 TEST_USERNAME=admin TEST_PASSWORD=admin123 k6 run login.js
// 注意：登录接口有账号+IP 维度暴力破解防护限流，大量失败登录会触发 429，
// 属预期防护行为；压测前需评估服务端限流阈值，避免失败率指标失真。
import http from 'k6/http';
import { check, sleep } from 'k6';

// 后端地址与测试账号，默认指向本地开发环境
const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const USERNAME = __ENV.TEST_USERNAME || 'admin';
const PASSWORD = __ENV.TEST_PASSWORD || 'admin123';

export const options = {
  scenarios: {
    login: {
      // 渐进加压：1 → 20 → 0，总时长约 2 分钟
      executor: 'ramping-vus',
      startVUs: 1,
      stages: [
        { duration: '60s', target: 20 }, // 1 分钟内从 1 爬升到 20
        { duration: '40s', target: 20 }, // 20 并发保持
        { duration: '20s', target: 0 }, // 回落到 0
      ],
      gracefulRampDown: '10s',
    },
  },
  thresholds: {
    // 失败率 < 1%
    http_req_failed: ['rate<0.01'],
    // 95 分位延迟 < 500ms
    http_req_duration: ['p(95)<500'],
  },
};

export default function () {
  const res = http.post(
    `${BASE_URL}/api/v1/login`,
    JSON.stringify({ username: USERNAME, password: PASSWORD }),
    { headers: { 'Content-Type': 'application/json' } }
  );

  // 响应为统一信封 {"code":0,...}；会话凭证经 HttpOnly Set-Cookie 下发
  check(res, {
    '状态码 200': (r) => r.status === 200,
    '业务 code=0': (r) => {
      try {
        return r.json('code') === 0;
      } catch (e) {
        return false;
      }
    },
    '下发会话 Cookie': (r) => {
      try {
        const arr = r.cookies['unideploy_token'];
        return !!(arr && arr.length > 0 && arr[0].value);
      } catch (e) {
        return false;
      }
    },
  });

  sleep(1);
}
