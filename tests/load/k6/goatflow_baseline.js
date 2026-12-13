import http from 'k6/http';
import { check, fail, sleep } from 'k6';
import { Counter, Trend } from 'k6/metrics';

const baseURL = (__ENV.BASE_URL || 'http://localhost:8082').replace(/\/+$/, '');
const targetVUs = Math.max(1, Number(__ENV.GF_LOAD_VUS || '1000'));
const rampUpDuration = __ENV.GF_LOAD_RAMP_UP || '20s';
const holdDuration = __ENV.GF_LOAD_HOLD || '40s';
const rampDownDuration = __ENV.GF_LOAD_RAMP_DOWN || '10s';
const sleepSeconds = Number(__ENV.GF_LOAD_SLEEP_SECONDS || '1');
const username = __ENV.GF_LOAD_USERNAME || 'root@localhost';
const password = __ENV.GF_LOAD_PASSWORD || 'admin123';
const seedTickets = Math.max(1, Number(__ENV.GF_LOAD_SEED_TICKETS || '20'));
const includeWrites = !['false', '0', 'no', 'off'].includes(
  String(__ENV.GF_LOAD_INCLUDE_WRITES || 'true').trim().toLowerCase(),
);
const maxErrorRate = __ENV.GF_LOAD_MAX_ERROR_RATE || '0.05';
const p95Limit = __ENV.GF_LOAD_P95_LIMIT || '2000';
const redirects = Number(__ENV.GF_LOAD_REDIRECTS || '5');

const ALL_ENDPOINTS = [
  { name: 'health', method: 'GET', route: '/health', weight: 8, auth: false },
  { name: 'login_page', method: 'GET', route: '/login', weight: 5, auth: false },
  { name: 'customer_login_page', method: 'GET', route: '/customer/login', weight: 5, auth: false },
  { name: 'tickets_list', method: 'GET', route: '/api/v1/tickets', weight: 20, auth: true },
  { name: 'ticket_detail', method: 'GET', route: '/api/v1/tickets/:id', weight: 18, auth: true },
  { name: 'ticket_articles', method: 'GET', route: '/api/v1/tickets/:id/articles', weight: 10, auth: true },
  { name: 'tickets_search', method: 'GET', route: '/api/v1/search/tickets', weight: 12, auth: true },
  { name: 'queues_list', method: 'GET', route: '/api/v1/queues', weight: 8, auth: true },
  { name: 'dashboard_stats', method: 'GET', route: '/api/v1/statistics/dashboard', weight: 10, auth: true },
  { name: 'ticket_create', method: 'POST', route: '/api/v1/tickets', weight: 4, auth: true, write: true },
];

const activeEndpoints = includeWrites
  ? ALL_ENDPOINTS
  : ALL_ENDPOINTS.filter((ep) => !ep.write);

const epTrends = {};
const epReqs = {};
const epErrs = {};
for (const ep of ALL_ENDPOINTS) {
  epTrends[ep.name] = new Trend(`gf_ep_${ep.name}_ms`, true);
  epReqs[ep.name] = new Counter(`gf_ep_${ep.name}_reqs`);
  epErrs[ep.name] = new Counter(`gf_ep_${ep.name}_errs`);
}

function splitDuration(raw) {
  const m = /^(\d+)(ms|s|m|h)$/.exec(String(raw).trim());
  if (!m) {
    return [raw, raw];
  }
  let val = Number(m[1]);
  let unit = m[2];
  if (unit === 'm') {
    val *= 60;
    unit = 's';
  } else if (unit === 'h') {
    val *= 3600;
    unit = 's';
  }
  const first = Math.max(1, Math.floor(val / 2));
  const second = Math.max(1, val - first);
  return [`${first}${unit}`, `${second}${unit}`];
}

const [rampWarm, rampFull] = splitDuration(rampUpDuration);

export const options = {
  scenarios: {
    baseline: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: rampWarm, target: Math.max(1, Math.floor(targetVUs / 4)) },
        { duration: rampFull, target: targetVUs },
        { duration: holdDuration, target: targetVUs },
        { duration: rampDownDuration, target: 0 },
      ],
      gracefulRampDown: '10s',
    },
  },
  thresholds: {
    http_req_failed: [`rate<${maxErrorRate}`],
    http_req_duration: [`p(95)<${p95Limit}`],
  },
};

function parseJSONSafe(resp) {
  try {
    return resp.json();
  } catch (_) {
    return null;
  }
}

function extractIDList(body, nestedKey) {
  const out = [];
  if (!body || typeof body !== 'object') {
    return out;
  }
  let list = [];
  if (Array.isArray(body.data)) {
    list = body.data;
  } else if (body.data && Array.isArray(body.data[nestedKey])) {
    list = body.data[nestedKey];
  } else if (Array.isArray(body[nestedKey])) {
    list = body[nestedKey];
  } else if (Array.isArray(body)) {
    list = body;
  }
  for (const item of list) {
    if (item && Number.isFinite(Number(item.id)) && Number(item.id) > 0) {
      out.push(Number(item.id));
    }
  }
  return out;
}

export function setup() {
  const loginResp = http.post(
    `${baseURL}/api/v1/auth/login`,
    JSON.stringify({ login: username, password }),
    {
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      tags: { endpoint: 'setup_login', name: '/api/v1/auth/login' },
    },
  );
  if (loginResp.status !== 200) {
    fail(`setup login failed: status=${loginResp.status} body=${loginResp.body}`);
  }
  const loginBody = parseJSONSafe(loginResp);
  const token = loginBody && loginBody.access_token;
  if (!token) {
    fail(`setup login returned no access_token: body=${loginResp.body}`);
  }

  const authHeaders = {
    Authorization: `Bearer ${token}`,
    Accept: 'application/json',
    'Content-Type': 'application/json',
  };

  let queueID = 1;
  const queuesResp = http.get(`${baseURL}/api/v1/queues`, {
    headers: authHeaders,
    tags: { endpoint: 'setup_queues', name: '/api/v1/queues' },
  });
  if (queuesResp.status === 200) {
    const queueIDs = extractIDList(parseJSONSafe(queuesResp), 'queues');
    if (queueIDs.length > 0) {
      queueID = queueIDs[0];
    }
  }

  const ticketIDs = [];
  const listResp = http.get(`${baseURL}/api/v1/tickets?limit=50&page=1`, {
    headers: authHeaders,
    tags: { endpoint: 'setup_tickets', name: '/api/v1/tickets' },
  });
  if (listResp.status === 200) {
    for (const id of extractIDList(parseJSONSafe(listResp), 'tickets')) {
      if (!ticketIDs.includes(id)) {
        ticketIDs.push(id);
      }
    }
  }

  for (let i = ticketIDs.length + 1; ticketIDs.length < seedTickets; i += 1) {
    const payload = JSON.stringify({
      title: `Baseline loadtest ticket #${i}`,
      queue_id: queueID,
      priority_id: 3,
      state_id: 1,
      type_id: 1,
      body: `Seeded ticket ${i} for 1000 VU baseline load testing`,
      customer_email: 'loadtest@example.com',
    });
    const createResp = http.post(`${baseURL}/api/v1/tickets`, payload, {
      headers: authHeaders,
      tags: { endpoint: 'setup_seed_ticket', name: '/api/v1/tickets' },
    });
    if (createResp.status !== 200 && createResp.status !== 201) {
      fail(`setup seed ticket failed: status=${createResp.status} body=${createResp.body}`);
    }
    const createdBody = parseJSONSafe(createResp);
    const createdID = Number(
      (createdBody && createdBody.data && createdBody.data.id) ||
        (createdBody && createdBody.id) ||
        0,
    );
    if (createdID > 0 && !ticketIDs.includes(createdID)) {
      ticketIDs.push(createdID);
    } else {
      break;
    }
  }

  if (ticketIDs.length === 0) {
    fail('setup found/seeded 0 ticket IDs for baseline load test');
  }

  return { token, queueID, ticketIDs };
}

function chooseEndpoint() {
  let total = 0;
  for (const ep of activeEndpoints) {
    total += ep.weight;
  }
  let cursor = Math.random() * total;
  for (const ep of activeEndpoints) {
    cursor -= ep.weight;
    if (cursor <= 0) {
      return ep;
    }
  }
  return activeEndpoints[activeEndpoints.length - 1];
}

export default function (data) {
  const ep = chooseEndpoint();
  const headers = ep.auth
    ? {
        Authorization: `Bearer ${data.token}`,
        Accept: 'application/json',
        'Content-Type': 'application/json',
      }
    : {};

  const ticketID =
    data.ticketIDs[Math.floor(Math.random() * data.ticketIDs.length)];

  let url = `${baseURL}${ep.route}`;
  let body = null;

  switch (ep.name) {
    case 'tickets_list':
      url = `${baseURL}/api/v1/tickets?limit=20&page=1`;
      break;
    case 'ticket_detail':
      url = `${baseURL}/api/v1/tickets/${ticketID}`;
      break;
    case 'ticket_articles':
      url = `${baseURL}/api/v1/tickets/${ticketID}/articles`;
      break;
    case 'tickets_search':
      url = `${baseURL}/api/v1/search/tickets?q=baseline&limit=20`;
      break;
    case 'ticket_create':
      body = JSON.stringify({
        title: `Loadtest VU${__VU} iter${__ITER}`,
        queue_id: data.queueID,
        priority_id: 3,
        state_id: 1,
        type_id: 1,
        body: `Loadtest payload from VU ${__VU} iteration ${__ITER}`,
        customer_email: 'loadtest@example.com',
      });
      break;
    default:
      break;
  }

  const resp = http.request(ep.method, url, body, {
    headers,
    redirects,
    tags: { endpoint: ep.name, name: ep.route },
  });

  epReqs[ep.name].add(1);
  if (resp && resp.timings && Number.isFinite(resp.timings.duration)) {
    epTrends[ep.name].add(resp.timings.duration);
  }
  const ok = resp.status >= 200 && resp.status < 400;
  if (!ok) {
    epErrs[ep.name].add(1);
  }

  check(resp, {
    'status 2xx/3xx': (r) => r.status >= 200 && r.status < 400,
  });

  sleep(sleepSeconds);
}
