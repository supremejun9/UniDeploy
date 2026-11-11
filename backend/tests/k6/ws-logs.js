// K5 WS 日志流：GET /api/v1/pipeline-runs/:id/logs/ws?ticket=...（xterm 实时日志）
// 票据链路：cookie 调 /api/v1/ws-ticket → 60s 一次性 ticket → WS 查询参数携带。
// 观测：连接建立耗时、保持期内收到的消息数（后端会先回放存量日志再保持推送）。
// 运行示例：
//   BASE_URL=http://localhost:8080 TEST_USERNAME=admin TEST_PASSWORD=<密码> k6 run ws-logs.js
import http from 'k6/http';
import ws from 'k6/ws';
import { check, sleep } from 'k6';
import { Trend, Counter } from 'k6/metrics';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const USERNAME = __ENV.TEST_USERNAME || 'admin';
const PASSWORD = __ENV.TEST_PASSWORD || 'admin123';
const VUS = parseInt(__ENV.WS_VUS || '20', 10);
const DURATION = __ENV.WS_DURATION || '30s';
const HOLD_SECONDS = parseInt(__ENV.WS_HOLD || '8', 10);

const wsSetupMs = new Trend('ws_setup_ms');
const wsMessages = new Counter('ws_messages_received');
const wsFailures = new Counter('ws_failures');

export const options = {
  scenarios: {
    wslogs: {
      executor: 'constant-vus',
      vus: VUS,
      duration: DURATION,
    },
  },
  thresholds: {
    ws_failures: ['count<5'],
    ws_setup_ms: ['p(95)<500'],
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

function pickRunId(token) {
  const res = http.get(`${BASE_URL}/api/v1/pipeline-runs?page=1&page_size=1`, {
    headers: { Cookie: `unideploy_token=${token}` },
  });
  try {
    const items = res.json('data.items');
    if (items && items.length > 0) return items[0].id;
  } catch (e) { /* fallthrough */ }
  throw new Error('流水线运行列表为空：WS 日志压测需要至少一条 run（先在页面触发一次构建）');
}

export function setup() {
  const token = login();
  return { token, runId: pickRunId(token) };
}

export default function (data) {
  const cookie = { headers: { Cookie: `unideploy_token=${data.token}` } };
  const tr = http.get(`${BASE_URL}/api/v1/ws-ticket`, cookie);
  let ticket = '';
  try {
    ticket = tr.json('data.ticket') || '';
  } catch (e) { /* fallthrough */ }
  if (!tr.status || tr.status !== 200 || !ticket) {
    wsFailures.add(1);
    sleep(1);
    return;
  }

  const url = `${BASE_URL.replace(/^http/, 'ws')}/api/v1/pipeline-runs/${data.runId}/logs/ws?ticket=${ticket}`;
  const started = Date.now();
  let opened = false;
  let messages = 0;

  // 终态 run 的日志流：服务端回放完全部存量日志后正常关闭——
  // 「收到 ≥1 条消息后关闭」是健康路径，不算失败；只有建连失败或零消息才算
  ws.connect(url, {}, function (socket) {
    socket.on('open', () => {
      opened = true;
      wsSetupMs.add(Date.now() - started);
    });
    socket.on('message', () => messages++);
    socket.setTimeout(() => socket.close(), HOLD_SECONDS * 1000);
  });

  if (!opened || (messages === 0 && Date.now() - started < 2000)) {
    wsFailures.add(1);
  }
}
