// K7 审批+接管混合峰（读路径混合压测）：
//   GET /api/v1/deployments?status=pending_approval   审批待办列表（互斥索引 0012 反面）
//   GET /api/v1/takeover/tasks                        接管任务列表（sync_status 索引 0048）
//   GET /api/v1/approvals 或部署审批相关读接口
// 写操作（approve/execute 会真实推进部署/接管状态机）默认关闭，RUN_WRITE=1 且
// 环境存在可操作对象时才执行——压测环境随意开启会产生真实副作用。
// 运行示例：
//   BASE_URL=http://localhost:8080 TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run approval-takeover.js
import http from 'k6/http';
import { check, sleep } from 'k6';
import { Trend, Counter } from 'k6/metrics';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const USERNAME = __ENV.TEST_USERNAME || 'admin';
const PASSWORD = __ENV.TEST_PASSWORD || 'admin123';
const VUS = parseInt(__ENV.MIX_VUS || '20', 10);
const DURATION = __ENV.MIX_DURATION || '30s';
const RUN_WRITE = __ENV.RUN_WRITE === '1';

const approvalListMs = new Trend('approval_list_ms');
const takeoverListMs = new Trend('takeover_list_ms');
const mixFailures = new Counter('mix_failures');

export const options = {
  scenarios: {
    mix: {
      executor: 'constant-vus',
      vus: VUS,
      duration: DURATION,
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    http_req_duration: ['p(95)<800'],
    mix_failures: ['count<3'],
  },
};

function login() {
  const res = http.post(
    `${BASE_URL}/api/v1/login`,
    JSON.stringify({ username: USERNAME, password: PASSWORD }),
    { headers: { 'Content-Type': 'application/json' } }
  );
  const arr = res.cookies['unideploy_token'];
  const token = arr && arr.length > 0 ? arr[0].value : '';
  if (!token) throw new Error(`登录失败：HTTP ${res.status} ${res.body}`);
  return token;
}

export function setup() {
  return { token: login() };
}

export default function (data) {
  const params = { headers: { Cookie: `unideploy_token=${data.token}` } };

  // 1) 审批待办：状态过滤列表（K7 关注 0012 互斥索引下的列表查询）
  let t0 = Date.now();
  const pending = http.get(`${BASE_URL}/api/v1/deployments?status=pending_approval&page=1&page_size=20`, params);
  approvalListMs.add(Date.now() - t0);
  check(pending, { '审批待办 200': (r) => r.status === 200 });

  // 2) 接管任务列表 + 首条任务详情（K7 关注 0048 sync_status 索引）
  t0 = Date.now();
  const tasks = http.get(`${BASE_URL}/api/v1/takeover/tasks?page=1&page_size=20`, params);
  takeoverListMs.add(Date.now() - t0);
  check(tasks, { '接管任务 200': (r) => r.status === 200 });

  // 3) 可选写路径：审批通过（仅 RUN_WRITE=1 且存在待审批部署时）
  if (RUN_WRITE) {
    try {
      const items = pending.json('data.items');
      if (items && items.length > 0) {
        const id = items[0].id;
        const approve = http.post(
          `${BASE_URL}/api/v1/deployments/${id}/approval/approve`,
          JSON.stringify({ comment: 'k6 压测审批' }),
          { headers: { 'Content-Type': 'application/json', Cookie: `unideploy_token=${data.token}` } }
        );
        check(approve, { '审批提交非 5xx': (r) => r.status < 500 });
        if (approve.status >= 500) mixFailures.add(1);
      }
    } catch (e) {
      mixFailures.add(1);
    }
  }

  sleep(0.2);
}
