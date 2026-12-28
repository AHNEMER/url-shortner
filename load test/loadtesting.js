import http from 'k6/http';
import { check, group, sleep } from 'k6';
import { Rate, Trend } from 'k6/metrics';

const BASE_URL = __ENV.BASE_URL || 'http://localhost:8080';
const CASE = (__ENV.CASE || 'mixed').toLowerCase();
const CACHE = (__ENV.CACHE || 'off').toLowerCase();
const LINK_COUNT = Number(__ENV.LINK_COUNT || 100);
const SOAK_DURATION = __ENV.SOAK_DURATION || '45m';
const EXPIRE_SECONDS = Number(__ENV.EXPIRE_SECONDS || 3);
const QUICK = (__ENV.QUICK || '') === '1';

const shortenDuration = new Trend('fold_shorten_duration');
const redirectDuration = new Trend('fold_redirect_duration');
const healthDuration = new Trend('fold_health_duration');
const errorRate = new Rate('fold_error_rate');

const JSON_HEADERS = { headers: { 'Content-Type': 'application/json' } };
const REUSE_URL = 'https://example.com/fold-load/reuse';
const ZIPF_CDF = buildZipfCdf(LINK_COUNT);
const CORRECTNESS_CASES = ['health', 'invalid', 'missing', 'expired'];
const PERFORMANCE_CASES = [
  'shorten-reuse',
  'shorten-unique',
  'redirect',
  'redirect-cold',
  'redirect-warm',
  'load',
  'mixed',
  'spike',
  'stress',
  'soak',
];

http.setResponseCallback(responseCallback());

function responseCallback() {
  if (CASE === 'health') return http.expectedStatuses(200);
  if (CASE === 'invalid') return http.expectedStatuses(200, 400, 405);
  if (CASE === 'missing') return http.expectedStatuses(200, 404);
  if (CASE === 'expired') return http.expectedStatuses(200, 302, 404);
  return http.expectedStatuses(200, 302);
}

function buildZipfCdf(n, exponent = 1.07) {
  const weights = [];
  let sum = 0;
  for (let rank = 1; rank <= n; rank += 1) {
    const weight = 1 / Math.pow(rank, exponent);
    weights.push(weight);
    sum += weight;
  }
  let cumulative = 0;
  return weights.map((weight) => {
    cumulative += weight / sum;
    return cumulative;
  });
}

function pickZipfIndex() {
  const roll = Math.random();
  for (let i = 0; i < ZIPF_CDF.length; i += 1) {
    if (roll <= ZIPF_CDF[i]) return i;
  }
  return ZIPF_CDF.length - 1;
}

function uniqueValues(items) {
  const seen = {};
  const out = [];
  for (const item of items) {
    if (!seen[item]) {
      seen[item] = true;
      out.push(item);
    }
  }
  return out;
}

function randomMissingCode() {
  const alphabet = 'abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789';
  let code = '';
  for (let i = 0; i < 6; i += 1) {
    code += alphabet[Math.floor(Math.random() * alphabet.length)];
  }
  return code;
}

function postShorten(url, expiresInSeconds) {
  const body = { url };
  if (expiresInSeconds) body.expiresInSeconds = expiresInSeconds;
  return http.post(`${BASE_URL}/api/shorten`, JSON.stringify(body), JSON_HEADERS);
}

function uniqueUrl(prefix) {
  return `https://example.com/fold-load/${prefix}/${__VU}/${__ITER}/${Date.now()}`;
}

function mark(ok) {
  errorRate.add(!ok);
}

function perfThresholds(p95Ms) {
  return {
    http_req_failed: ['rate<0.01'],
    fold_error_rate: ['rate<0.01'],
    http_req_duration: [`p(95)<${p95Ms}`],
  };
}

function caseOptions() {
  switch (CASE) {
    case 'health':
    case 'invalid':
    case 'missing':
    case 'expired':
      return {
        vus: 1,
        iterations: CASE === 'missing' ? 20 : 1,
        maxDuration: CASE === 'expired' ? '30s' : '20s',
        maxRedirects: 0,
        thresholds: {
          fold_error_rate: ['rate<0.01'],
        },
      };
    case 'shorten-reuse':
      return {
        vus: 25,
        duration: QUICK ? '10s' : '20s',
        maxRedirects: 0,
        thresholds: {
          ...perfThresholds(500),
          fold_shorten_duration: ['p(95)<500'],
        },
      };
    case 'shorten-unique':
      return {
        vus: 10,
        duration: QUICK ? '15s' : '30s',
        maxRedirects: 0,
        thresholds: {
          ...perfThresholds(600),
          fold_shorten_duration: ['p(95)<600'],
        },
      };
    case 'redirect':
    case 'redirect-warm':
      return {
        vus: 20,
        duration: QUICK ? '15s' : '30s',
        maxRedirects: 0,
        thresholds: {
          ...perfThresholds(300),
          fold_redirect_duration: ['p(95)<300'],
        },
      };
    case 'redirect-cold':
      return {
        vus: 20,
        duration: QUICK ? '15s' : '30s',
        maxRedirects: 0,
        thresholds: {
          ...perfThresholds(600),
          fold_redirect_duration: ['p(95)<600'],
        },
      };
    case 'load':
      return {
        vus: 20,
        duration: QUICK ? '60s' : '5m',
        maxRedirects: 0,
        thresholds: {
          ...perfThresholds(400),
          fold_redirect_duration: ['p(95)<350'],
          fold_shorten_duration: ['p(95)<600'],
        },
      };
    case 'mixed':
      return {
        vus: 16,
        duration: QUICK ? '30s' : '2m',
        maxRedirects: 0,
        thresholds: {
          ...perfThresholds(400),
          fold_redirect_duration: ['p(95)<350'],
          fold_shorten_duration: ['p(95)<600'],
        },
      };
    case 'spike':
      return {
        maxRedirects: 0,
        stages: QUICK
          ? [
              { duration: '8s', target: 10 },
              { duration: '6s', target: 40 },
              { duration: '10s', target: 40 },
              { duration: '6s', target: 10 },
              { duration: '5s', target: 0 },
            ]
          : [
              { duration: '15s', target: 10 },
              { duration: '10s', target: 80 },
              { duration: '20s', target: 80 },
              { duration: '10s', target: 10 },
              { duration: '10s', target: 0 },
            ],
        thresholds: {
          ...perfThresholds(700),
          fold_redirect_duration: ['p(95)<700'],
        },
      };
    case 'stress':
      return {
        maxRedirects: 0,
        stages: QUICK
          ? [
              { duration: '15s', target: 30 },
              { duration: '25s', target: 50 },
              { duration: '10s', target: 0 },
            ]
          : [
              { duration: '30s', target: 50 },
              { duration: '45s', target: 50 },
              { duration: '30s', target: 200 },
              { duration: '45s', target: 200 },
              { duration: '30s', target: 500 },
              { duration: '45s', target: 500 },
              { duration: '20s', target: 0 },
            ],
        thresholds: {
          http_req_failed: [{ threshold: 'rate<0.01', abortOnFail: true, delayAbortEval: '15s' }],
          fold_error_rate: [{ threshold: 'rate<0.01', abortOnFail: true, delayAbortEval: '15s' }],
          http_req_duration: [{ threshold: 'p(95)<500', abortOnFail: true, delayAbortEval: '15s' }],
          fold_redirect_duration: [{ threshold: 'p(95)<500', abortOnFail: true, delayAbortEval: '15s' }],
        },
      };
    case 'soak':
      return {
        vus: 12,
        duration: QUICK ? (__ENV.SOAK_DURATION || '90s') : SOAK_DURATION,
        maxRedirects: 0,
        thresholds: {
          ...perfThresholds(500),
          fold_redirect_duration: ['p(95)<400'],
          fold_shorten_duration: ['p(95)<700'],
        },
      };
    default:
      throw new Error(`Unknown CASE "${CASE}".`);
  }
}

export const options = caseOptions();

function seedLinks(prefix) {
  const links = [];
  for (let i = 0; i < LINK_COUNT; i += 1) {
    const url = `https://example.com/fold-load/${prefix}/${i}`;
    const res = postShorten(url);
    const code = res.json('code');
    if (res.status !== 200 || !code) {
      throw new Error(`Could not seed link ${i} for ${prefix}.`);
    }
    links.push({ code, url });
  }
  return links;
}

function warmLinks(links) {
  for (const link of links) {
    const res = http.get(`${BASE_URL}/${link.code}`, { redirects: 0 });
    if (res.status !== 302) {
      throw new Error(`Could not warm ${link.code}.`);
    }
  }
}

function seedRace() {
  const raceUrl = `https://example.com/fold-load/race-${Date.now()}`;
  const requests = [];
  for (let i = 0; i < 40; i += 1) {
    requests.push({
      method: 'POST',
      url: `${BASE_URL}/api/shorten`,
      body: JSON.stringify({ url: raceUrl }),
      params: JSON_HEADERS,
    });
  }
  const responses = http.batch(requests);
  const codes = [];
  for (const res of responses) {
    if (res.status !== 200) {
      throw new Error(`Race shorten failed with status ${res.status}.`);
    }
    codes.push(res.json('code'));
  }
  const unique = uniqueValues(codes);
  if (unique.length !== 1) {
    throw new Error(`Race produced ${unique.length} codes: ${unique.join(', ')}`);
  }
  return { raceUrl, raceCode: unique[0] };
}

export function setup() {
  const health = http.get(`${BASE_URL}/api/health`);
  if (health.status !== 200) {
    throw new Error(`API is not healthy at ${BASE_URL}. Start Fold before running a case.`);
  }

  if (CASE === 'shorten-reuse') {
    return seedRace();
  }

  const needsLinks = [
    'redirect',
    'redirect-cold',
    'redirect-warm',
    'load',
    'mixed',
    'spike',
    'stress',
    'soak',
  ].includes(CASE);

  if (!needsLinks) {
    return { links: [] };
  }

  const links = seedLinks(CASE);
  if (CASE === 'redirect-warm' || CASE === 'redirect') {
    warmLinks(links);
  }
  return { links };
}

function healthCase() {
  const res = http.get(`${BASE_URL}/api/health`);
  healthDuration.add(res.timings.duration);
  const ok = check(res, {
    'health status 200': (r) => r.status === 200,
    'health body ok': (r) => r.json('status') === 'ok',
  });
  mark(ok);
}

function shortenReuseCase(data) {
  const sequential = postShorten(REUSE_URL);
  shortenDuration.add(sequential.timings.duration);
  const sequentialOk = check(sequential, {
    'reuse shorten status 200': (r) => r.status === 200,
    'reuse shorten has code': (r) => Boolean(r.json('code')),
    'reuse shorten keeps url': (r) => r.json('originalUrl') === REUSE_URL,
  });
  mark(sequentialOk);

  const raced = postShorten(data.raceUrl);
  shortenDuration.add(raced.timings.duration);
  const racedOk = check(raced, {
    'race shorten status 200': (r) => r.status === 200,
    'race shorten returns the one code': (r) => r.json('code') === data.raceCode,
  });
  mark(racedOk);
}

function shortenUniqueCase() {
  const url = uniqueUrl('unique');
  const res = postShorten(url);
  shortenDuration.add(res.timings.duration);
  const ok = check(res, {
    'unique shorten status 200': (r) => r.status === 200,
    'unique shorten has 6-char code': (r) => {
      const code = r.json('code');
      return typeof code === 'string' && code.length === 6;
    },
    'unique shorten returns original url': (r) => r.json('originalUrl') === url,
  });
  mark(ok);
}

function redirectLink(link) {
  const res = http.get(`${BASE_URL}/${link.code}`, { redirects: 0 });
  redirectDuration.add(res.timings.duration);
  const ok = check(res, {
    'redirect status 302': (r) => r.status === 302,
    'redirect location matches original': (r) => r.headers.Location === link.url,
  });
  mark(ok);
}

function redirectCase(data) {
  const link = CASE === 'redirect' ? data.links[0] : data.links[pickZipfIndex()];
  redirectLink(link);
}

function invalidCase() {
  group('empty url', () => {
    const res = postShorten('');
    const ok = check(res, {
      'empty url is 400': (r) => r.status === 400,
      'empty url has error': (r) => Boolean(r.json('error')),
    });
    mark(ok);
  });

  group('invalid host', () => {
    const res = postShorten('not a url');
    const ok = check(res, {
      'invalid host is 400': (r) => r.status === 400,
    });
    mark(ok);
  });

  group('unsupported scheme', () => {
    const res = postShorten('ftp://example.com/file');
    const ok = check(res, {
      'unsupported scheme is 400': (r) => r.status === 400,
    });
    mark(ok);
  });

  group('bad json', () => {
    const res = http.post(`${BASE_URL}/api/shorten`, '{', JSON_HEADERS);
    const ok = check(res, {
      'bad json is 400': (r) => r.status === 400,
    });
    mark(ok);
  });

  group('wrong method', () => {
    const res = http.get(`${BASE_URL}/api/shorten`);
    const ok = check(res, {
      'GET shorten is 405': (r) => r.status === 405,
    });
    mark(ok);
  });
}

function missingCase() {
  const repeated = http.get(`${BASE_URL}/zzzzzz`, { redirects: 0 });
  const repeatedOk = check(repeated, {
    'repeated unknown code is 404': (r) => r.status === 404,
  });
  mark(repeatedOk);

  const random = http.get(`${BASE_URL}/${randomMissingCode()}`, { redirects: 0 });
  const randomOk = check(random, {
    'random unknown code is 404': (r) => r.status === 404,
  });
  mark(randomOk);
}

function expiredCase() {
  const url = `https://example.com/fold-load/expired-${Date.now()}`;
  const created = postShorten(url, EXPIRE_SECONDS);
  const code = created.json('code');
  const createdOk = check(created, {
    'expired seed status 200': (r) => r.status === 200,
    'expired seed has code': () => Boolean(code),
  });
  mark(createdOk);
  if (!code) return;

  const live = http.get(`${BASE_URL}/${code}`, { redirects: 0 });
  const liveOk = check(live, {
    'unexpired link is 302': (r) => r.status === 302,
    'unexpired location matches': (r) => r.headers.Location === url,
  });
  mark(liveOk);

  sleep(EXPIRE_SECONDS + 1);

  const expired = http.get(`${BASE_URL}/${code}`, { redirects: 0 });
  const expiredOk = check(expired, {
    'expired link is 404': (r) => r.status === 404,
  });
  mark(expiredOk);
}

function realisticTraffic(data) {
  if (Math.random() < 0.05) {
    shortenUniqueCase();
    return;
  }
  redirectLink(data.links[pickZipfIndex()]);
}

export default function (data) {
  switch (CASE) {
    case 'health':
      healthCase();
      break;
    case 'shorten-reuse':
      shortenReuseCase(data);
      break;
    case 'shorten-unique':
      shortenUniqueCase();
      break;
    case 'redirect':
    case 'redirect-cold':
    case 'redirect-warm':
      redirectCase(data);
      break;
    case 'invalid':
      invalidCase();
      break;
    case 'missing':
      missingCase();
      break;
    case 'expired':
      expiredCase();
      return;
    case 'load':
    case 'mixed':
    case 'spike':
    case 'stress':
    case 'soak':
      realisticTraffic(data);
      break;
    default:
      throw new Error(`Unknown CASE "${CASE}".`);
  }

  if (!CORRECTNESS_CASES.includes(CASE)) {
    sleep(0.05);
  }
}

export function handleSummary(data) {
  const cacheNote = PERFORMANCE_CASES.includes(CASE) ? ` cache=${CACHE}` : '';
  return {
    stdout: `\nCASE=${CASE}${cacheNote}\n`,
    [`load test/results-${CASE}${CACHE === 'on' ? '-redis' : ''}.json`]: JSON.stringify(data, null, 2),
  };
}

/*
Run order: correctness → load → spike → stress → soak.
Do not start these from this file.

Correctness, 1 VU:
  k6 run -e CASE=health "load test/loadtesting.js"
  k6 run -e CASE=invalid "load test/loadtesting.js"
  k6 run -e CASE=missing "load test/loadtesting.js"
  k6 run -e CASE=expired "load test/loadtesting.js"
  k6 run -e CASE=shorten-reuse "load test/loadtesting.js"

Load, 95% Zipf redirects and 5% creates:
  k6 run -e CASE=redirect-cold "load test/loadtesting.js"
  k6 run -e CASE=redirect-warm "load test/loadtesting.js"
  k6 run -e CASE=load -e CACHE=off "load test/loadtesting.js"
  k6 run -e CASE=load -e CACHE=on "load test/loadtesting.js"
  k6 run -e CASE=mixed "load test/loadtesting.js"
  k6 run -e CASE=shorten-unique "load test/loadtesting.js"

Then:
  k6 run -e CASE=spike "load test/loadtesting.js"
  k6 run -e CASE=stress "load test/loadtesting.js"
  k6 run -e CASE=soak "load test/loadtesting.js"

Redis comparison:
  - CACHE=off: start the API with Redis unused.
  - CACHE=on: start the API with Redis enabled.
  - redirect-cold: flush Redis first, then run. Setup creates links and does not prefetch them.
  - redirect-warm: setup creates links and GETs each one before the measured run.

Notes:
  - Every redirect uses redirects: 0 and maxRedirects: 0.
  - missing hits one repeated unknown code and random unknown codes.
  - expired creates a short-lived link, reads it, waits, then expects 404.
  - shorten-reuse sends one new URL from 40 concurrent requests, then many VUs.
  - soak defaults to 45m. Override with -e SOAK_DURATION=30m or 60m.
  - stress ramps 50 → 200 → 500 and aborts if p95 or errors climb past 1% / 500ms.
*/
