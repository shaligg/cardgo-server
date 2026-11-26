import http from 'k6/http';
import ws from 'k6/ws';
import { check, sleep } from 'k6';
import { Counter, Rate, Trend } from 'k6/metrics';

const SCENARIO = (__ENV.SCENARIO || 'S2').toUpperCase();
const API_BASE = __ENV.API_BASE || 'http://127.0.0.1:8080';
const PASSWORD = __ENV.PASSWORD || 'local-smoke-password-v1';
const HEARTBEAT_MS = Number(__ENV.HEARTBEAT_MS || 15000);
const BIZ_INTERVAL_MS = Number(__ENV.BIZ_INTERVAL_MS || defaultBizInterval(SCENARIO));
const BIZ_STOP_BEFORE_CLOSE_MS = Number(__ENV.BIZ_STOP_BEFORE_CLOSE_MS || 15000);

const loginOk = new Rate('login_ok_rate');
const wsConnectOk = new Rate('ws_connect_ok_rate');
const authOk = new Rate('ws_auth_ok_rate');
const bizAckOk = new Rate('ws_biz_ack_ok_rate');

const wsAuthLatency = new Trend('ws_auth_latency_ms');
const wsBizRTT = new Trend('ws_biz_rtt_ms');
const wsSessionLife = new Trend('ws_session_lifetime_ms');

const wsErrorEvents = new Counter('ws_error_events');
const wsServerFullEvents = new Counter('ws_server_full_events');
const enterUnavailableEvents = new Counter('enter_unavailable_events');
const wsBizSent = new Counter('ws_biz_sent_total');
const wsBizAcked = new Counter('ws_biz_acked_total');

const scenarioCfg = buildScenarioConfig(SCENARIO);

// k6 为每个 VU 保留独立状态；重连沿用账号令牌，不重复注册或密码登录。
let registered = false;
let sessionToken = '';
let retryDelay = 1;
let retryAfter = 0;
let kicked = false;

export const options = {
  scenarios: {
    online: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: scenarioCfg.stages,
      gracefulRampDown: '30s',
    },
  },
  summaryTrendStats: ['avg', 'min', 'med', 'max', 'p(90)', 'p(95)', 'p(99)'],
  thresholds: buildThresholds(SCENARIO),
};

export default function () {
  if (kicked) {
    sleep(30);
    return;
  }
  retryAfter = 0;
  wsServerFullEvents.add(0);
  enterUnavailableEvents.add(0);
  wsBizAcked.add(0);
  const account = `k6_${SCENARIO.toLowerCase()}_${__VU}`;
  const loginRes = enterGame(account);
  if (!loginRes.ok) {
    if (SCENARIO !== 'S3' || !loginRes.unavailable) loginOk.add(false);
    waitBeforeRetry();
    return;
  }
  loginOk.add(true);

  let authSucceeded = false;
  let sawServerFull = false;
  const pendingBiz = {};
  const sessionStartMs = Date.now();

  const wsRes = ws.connect(loginRes.wsAddr, { tags: { scenario: SCENARIO } }, function (socket) {
    let seq = 1;
    const authSeq = seq++;
    const authSentAt = Date.now();
    const bizStopAt = Date.now() + Math.max(scenarioCfg.socketLiveMs-BIZ_STOP_BEFORE_CLOSE_MS, 0);

    socket.on('open', function () {
      socket.send(
        JSON.stringify({
          seq: authSeq,
          type: 'auth_req',
          ts: epochSec(),
          payload: {
            ticket: loginRes.ticket,
          },
        }),
      );
    });

    socket.on('message', function (raw) {
      let msg = null;
      try {
        msg = JSON.parse(raw);
      } catch (e) {
        wsErrorEvents.add(1);
        return;
      }

      if (msg.type === 'auth_ack') {
        authSucceeded = true;
        wsAuthLatency.add(Date.now() - authSentAt);
        return;
      }

      if (msg.type === 'biz_ack') {
        const sentAt = pendingBiz[msg.seq];
        if (sentAt !== undefined) {
          wsBizAcked.add(1);
          wsBizRTT.add(Date.now() - sentAt);
          bizAckOk.add(true);
          delete pendingBiz[msg.seq];
        }
        return;
      }

      if (msg.type === 'server_full') {
        sawServerFull = true;
        wsServerFullEvents.add(1);
        socket.close();
        return;
      }

      if (msg.type === 'kick') {
        kicked = true;
        socket.close();
        return;
      }

      if (msg.type === 'error') {
        wsErrorEvents.add(1);
        return;
      }
    });

    socket.on('error', function () {
      wsErrorEvents.add(1);
    });

    socket.setInterval(function () {
      socket.send(
        JSON.stringify({
          seq: seq++,
          type: 'heartbeat_req',
          ts: epochSec(),
          payload: {},
        }),
      );
    }, HEARTBEAT_MS);

    socket.setInterval(function () {
      if (!authSucceeded) {
        return;
      }
      if (Date.now() >= bizStopAt) {
        return;
      }
      const bizSeq = seq++;
      pendingBiz[bizSeq] = Date.now();
      wsBizSent.add(1);

      socket.send(
        JSON.stringify({
          seq: bizSeq,
          type: 'biz_req',
          op_code: 1001,
          ts: epochSec(),
          payload: {},
        }),
      );
    }, BIZ_INTERVAL_MS);

    socket.setTimeout(function () {
      socket.close();
    }, scenarioCfg.socketLiveMs);
  });

  if (wsRes && wsRes.status !== 101 && containsServerFull(wsRes.body)) {
    sawServerFull = true;
    wsServerFullEvents.add(1);
  }

  for (const key in pendingBiz) {
    if (Object.prototype.hasOwnProperty.call(pendingBiz, key)) {
      bizAckOk.add(false);
    }
  }

  // S3 的明确满载是准入结果，不重复计为 WS 连接或验票故障。
  if (SCENARIO !== 'S3' || !sawServerFull) {
    wsConnectOk.add(Boolean(wsRes && wsRes.status === 101));
    authOk.add(authSucceeded);
  }
  wsSessionLife.add(Date.now() - sessionStartMs);

  if (SCENARIO !== 'S3' && sawServerFull) {
    wsErrorEvents.add(1);
  }
  if (authSucceeded) retryDelay = 1;
  waitBeforeRetry();
}

function enterGame(account) {
  const payload = { account, password: PASSWORD };
  if (!registered) {
    const res = http.post(`${API_BASE}/api/register`, JSON.stringify(payload), {
      headers: { 'Content-Type': 'application/json' }, tags: { endpoint: 'register', scenario: SCENARIO },
    });
    const body = apiBody(res);
    registered = (res.status === 200 && body.code === 0) || (res.status === 409 && body.code === 'ACCOUNT_UNAVAILABLE');
    if (!registered) return { ok: false };
  }
  if (!sessionToken) {
    const res = http.post(`${API_BASE}/api/login`, JSON.stringify(payload), {
      headers: { 'Content-Type': 'application/json' }, tags: { endpoint: 'login', scenario: SCENARIO },
    });
    const body = apiBody(res);
    if (res.status !== 200 || body.code !== 0 || !body.data || !body.data.session_token) return { ok: false };
    sessionToken = body.data.session_token;
  }
  const res = http.post(`${API_BASE}/api/enter`, '{}', {
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${sessionToken}` },
    tags: { endpoint: 'enter', scenario: SCENARIO },
  });

  const body = apiBody(res);
  if (res.status === 401 && (body.code === 'AUTH_INVALID' || body.code === 'AUTH_EXPIRED')) {
    sessionToken = '';
  }
  if (res.status === 503 && body.code === 'NO_AVAILABLE_NODE') {
    enterUnavailableEvents.add(1);
    return { ok: false, unavailable: true };
  }
  if (!check(res, { 'enter http status is 200': (r) => r.status === 200 }) ||
      body.code !== 0 || !body.data || !body.data.ws_addr || !body.data.enter_ticket) {
    return { ok: false };
  }

  return {
    ok: true,
    wsAddr: body.data.ws_addr,
    ticket: body.data.enter_ticket,
  };
}

function apiBody(res) {
  if (res.status === 429 && res.headers) {
    const raw = res.headers['Retry-After'] || res.headers['retry-after'];
    const seconds = Number(raw);
    const delay = Number.isFinite(seconds) ? seconds : (Date.parse(raw) - Date.now()) / 1000;
    if (Number.isFinite(delay)) retryAfter = Math.max(retryAfter, delay);
  }
  try { return JSON.parse(res.body) || {}; } catch (e) { return {}; }
}

function waitBeforeRetry() {
  sleep(Math.max(retryAfter, Math.min(30, retryDelay * (1 + Math.random() * 0.2))));
  retryDelay = Math.min(30, retryDelay * 2);
}

function buildScenarioConfig(name) {
  const defaults = {
    S1: {
      stages: [
        { duration: __ENV.S1_RAMP_UP || '2m', target: Number(__ENV.S1_TARGET || 200) },
        { duration: __ENV.S1_HOLD || '8m', target: Number(__ENV.S1_TARGET || 200) },
        { duration: __ENV.S1_RAMP_DOWN || '1m', target: 0 },
      ],
    },
    S2: {
      stages: [
        { duration: __ENV.S2_RAMP_UP || '5m', target: Number(__ENV.S2_TARGET || 2000) },
        { duration: __ENV.S2_HOLD || '30m', target: Number(__ENV.S2_TARGET || 2000) },
        { duration: __ENV.S2_RAMP_DOWN || '2m', target: 0 },
      ],
    },
    S3: {
      stages: [
        { duration: __ENV.S3_RAMP_UP || '10m', target: Number(__ENV.S3_TARGET || 2200) },
        { duration: __ENV.S3_HOLD || '1m', target: Number(__ENV.S3_TARGET || 2200) },
        { duration: __ENV.S3_RAMP_DOWN || '1m', target: 0 },
      ],
    },
  };

  const selected = defaults[name] || defaults.S2;
  const totalMs = selected.stages.reduce((sum, stage) => sum + durationToMs(stage.duration), 0);
  const socketLiveMs = Number(__ENV.SOCKET_LIVE_MS || Math.max(totalMs + 5000, 10000));

  return {
    stages: selected.stages,
    socketLiveMs,
  };
}

function buildThresholds(name) {
  if (name === 'S3') {
    return {
      ws_biz_acked_total: ['count>0'],
      login_ok_rate: ['rate>=0.999'],
      ws_auth_ok_rate: ['rate>=0.900'],
      ws_connect_ok_rate: ['rate>=0.900'],
    };
  }

  return {
    login_ok_rate: ['rate>=0.999'],
    ws_auth_ok_rate: ['rate>=0.999'],
    ws_connect_ok_rate: ['rate>=0.995'],
    ws_biz_ack_ok_rate: ['rate>=0.990'],
    ws_auth_latency_ms: ['p(95)<2000'],
    ws_biz_rtt_ms: ['p(95)<50', 'p(99)<120'],
    ws_server_full_events: ['count==0'],
  };
}

function defaultBizInterval(name) {
  if (name === 'S1') {
    return 5000;
  }
  if (name === 'S2') {
    return 1000;
  }
  return 1500;
}

function durationToMs(raw) {
  const m = /^([0-9]+)(ms|s|m|h)$/.exec(String(raw).trim());
  if (!m) {
    return 0;
  }
  const value = Number(m[1]);
  const unit = m[2];
  if (unit === 'ms') {
    return value;
  }
  if (unit === 's') {
    return value * 1000;
  }
  if (unit === 'm') {
    return value * 60 * 1000;
  }
  if (unit === 'h') {
    return value * 60 * 60 * 1000;
  }
  return 0;
}

function containsServerFull(body) {
  if (!body) {
    return false;
  }
  if (typeof body === 'string') {
    return body.indexOf('SERVER_FULL') >= 0 || body.indexOf('server_full') >= 0;
  }
  return false;
}

function epochSec() {
  return Math.floor(Date.now() / 1000);
}
