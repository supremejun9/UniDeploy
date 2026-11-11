// K6 流水线触发风暴：POST /api/v1/pipelines/:id/build（DAG/Jenkins 双引擎入口）
// 观测：触发 API 延迟（受理是否在 500ms 内返回，批次 3.5 后受理与后台链已异步解耦）；
// 触发结果分三类——201 创建成功、带 run_id 的业务失败（引擎未就绪等，计 accepted 业务失败）、
// 500 系统错误（计 storm_failures）。压测产生的 run 会真实走后台链，建议压测后清理
// （或使用一次性流水线）。
// 运行示例：
//   BASE_URL=http://localhost:8080 TEST_USERNAME=admin TEST_PASSWORD=<密码> \
//   STORM_RATE=5 k6 run pipeline-storm.js
import http from 'k6/http';
import { check, sleep } from 'k6';
import { Counter } from 'k6/metrics';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const USERNAME = __ENV.TEST_USERNAME || 'admin';
const PASSWORD = __ENV.TEST_PASSWORD || 'admin123';
// 每秒触发次数（constant-arrival-rate）
const RATE = parseInt(__ENV.STORM_RATE || '5', 10);
const DURATION = __ENV.STORM_DURATION || '30s';

const triggerCreated = new Counter('storm_created');
const triggerAcceptedFailed = new Counter('storm_accepted_failed'); // 受理成功但引擎失败（带 run_id）
const stormFailures = new Counter('storm_failures'); // 5xx 系统错误

export const options = {
  scenarios: {
    storm: {
      executor: 'constant-arrival-rate',
      rate: RATE,
      timeUnit: '1s',
      duration: DURATION,
      preAllocatedVUs: RATE * 2,
    },
  },
  thresholds: {
    // 不用 http_req_failed：它对所有非 2xx/3xx 计失败，而本场景的业务失败
    // （引擎未就绪等 4xx）恰是观测对象；系统级失败由 storm_failures 承担
    http_req_duration: ['p(95)<500'],
    storm_failures: ['count<3'],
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

function pickPipelineId(token) {
  // 流水线列表挂在应用维度：从最近一条 run 反查 pipeline_id（run 列表为全局路由）
  const res = http.get(`${BASE_URL}/api/v1/pipeline-runs?page=1&page_size=1`, {
    headers: { Cookie: `unideploy_token=${token}` },
  });
  try {
    const items = res.json('data.items');
    if (items && items.length > 0) return items[0].pipeline_id;
  } catch (e) { /* fallthrough */ }
  throw new Error('流水线运行列表为空：触发压测需要至少一条历史 run 反查 pipeline_id');
}

export function setup() {
  const token = login();
  return { token, pipelineId: pickPipelineId(token) };
}

export default function (data) {
  const res = http.post(
    `${BASE_URL}/api/v1/pipelines/${data.pipelineId}/build`,
    JSON.stringify({}),
    {
      headers: { 'Content-Type': 'application/json', Cookie: `unideploy_token=${data.token}` },
    }
  );
  check(res, { '响应非 5xx': (r) => r.status < 500 });
  if (res.status >= 500) {
    stormFailures.add(1);
    return;
  }
  if (res.status === 201) {
    triggerCreated.add(1);
    return;
  }
  // 4xx：受理链路上的业务失败（流水线未就绪/参数问题等），是否带 run_id 仅入日志
  if (res.status >= 400 && res.status < 500) {
    triggerAcceptedFailed.add(1);
    return;
  }
  stormFailures.add(1);
}
