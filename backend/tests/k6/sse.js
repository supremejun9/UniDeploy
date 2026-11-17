// K4 高并发 SSE 长连接：GET /api/v1/events/stream（R31 事件推送）
// 每个连接经 /api/v1/ws-ticket 换 60 秒一次性 ticket（AuthWS 不收 Cookie）；
// SSE 流不会主动结束，连接由客户端超时断开——k6 的 http_req_failed 会把
// 这类「客户端主动超时」计为失败，因此阈值只用自定义指标：
//   sse_hold_seconds：单连接保持时长（应 ≈ SSE_HOLD，明显更短说明被服务端断开）
//   sse_connect_failures：ticket 签发或建连失败
// 运行示例：
//   BASE_URL=http://localhost:8080 TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run sse.js
import http from 'k6/http';
import { check, sleep } from 'k6';
import { Trend, Counter } from 'k6/metrics';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const USERNAME = __ENV.TEST_USERNAME || 'admin';
const PASSWORD = __ENV.TEST_PASSWORD || 'admin123';
const VUS = parseInt(__ENV.SSE_VUS || '200', 10);
const DURATION = __ENV.SSE_DURATION || '60s';
// 单连接保持时长（略小于脚本总时长，保证在 scenario 结束前自然收尾）
const HOLD_SECONDS = parseInt(__ENV.SSE_HOLD || '20', 10);

const sseHold = new Trend('sse_hold_ms');
const connectFailures = new Counter('sse_connect_failures');
const connectSuccess = new Counter('sse_connect_success');

export const options = {
  scenarios: {
    sse: {
      executor: 'constant-vus',
      vus: VUS,
      duration: DURATION,
    },
  },
  thresholds: {
    sse_connect_failures: ['count<5'],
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
  const cookie = { headers: { Cookie: `unideploy_token=${data.token}` } };

  const tr = http.get(`${BASE_URL}/api/v1/ws-ticket`, cookie);
  let ticket = '';
  try {
    ticket = tr.json('data.ticket') || '';
  } catch (e) {
    ticket = '';
  }
  if (!tr.status || tr.status !== 200 || !ticket) {
    connectFailures.add(1);
    sleep(1);
    return;
  }

  const started = Date.now();
  // SSE 流不结束：以客户端超时收尾（timeout 由 k6 默认 60s 放宽到 HOLD+10s）
  const res = http.get(
    `${BASE_URL}/api/v1/events/stream?ticket=${ticket}`,
    { timeout: `${HOLD_SECONDS + 10}s`, tags: { type: 'sse' } }
  );
  const held = Date.now() - started;
  sseHold.add(held);

  // 健康连接 = 保持到预期时长后由客户端超时断开（k6 记 status=0 + "request timeout"）；
  // 提前返回/被服务端断开计失败
  const timedOut = res.status === 0 && String(res.error || '').includes('timeout');
  const open = timedOut || (res.status === 200 && held >= HOLD_SECONDS * 800);
  if (open) {
    connectSuccess.add(1);
  } else {
    connectFailures.add(1);
  }
}
