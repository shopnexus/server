import { config } from './config.js';
import { targets } from './thresholds.js';
import { useSteps } from './steps.js';

// A capacity run steps the concurrent users up and checks each step's p95
// on its own, so earlier fast steps do not hide a slow one.
const steps = useSteps(config.ccuSteps, config.stepRamp, config.stepHold);
const guestShare = 1 - config.memberShare;

// The p95 targets each step must meet, from thresholds.js: the screens
// people wait on while browsing.
const ux = [
  ['guest', 'http_req_duration{journey:guest}', guestShare > 0],
  ['member', 'http_req_duration{journey:member}', config.memberShare > 0],
  ['search', 'http_req_duration{name:/v1/search}', true],
  ['home', 'http_req_duration{name:/v1/screens/home}', true],
  ['listing', 'http_req_duration{name:/v1/screens/listing/{id}}', true],
].filter(([, , on]) => on).map(([label, metric]) => ({
  label, metric, limits: targets[metric].filter((t) => t.startsWith('p(95)')),
}));
const failedLimit = 'rate<0.01';

// withStep adds the step tag to a metric name, beside any tag it has.
function withStep(metric, step) {
  return metric.endsWith('}') ? `${metric.slice(0, -1)},step:${step}}` : `${metric}{step:${step}}`;
}

// users holds share of each step's users, one VU each: a closed model, as
// a person waits for a screen before the next tap, so VUs are the CCU.
function users(exec, share) {
  return {
    executor: 'ramping-vus',
    exec,
    startVUs: 0,
    stages: steps.flatMap((s) => {
      const target = Math.round(s.ccu * share);
      return [{ duration: `${config.stepRamp}s`, target }, { duration: `${config.stepHold}s`, target }];
    }),
    gracefulRampDown: '30s',
  };
}

export function capacityScenarios() {
  const scenarios = {};
  if (guestShare > 0) scenarios.guest = users('guest', guestShare);
  if (config.memberShare > 0) scenarios.member = users('member', config.memberShare);
  // Each signed-in user also has the app open, holding its socket.
  if (config.memberShare > 0 && config.appSockets) scenarios.socket = users('socket', config.memberShare);
  return scenarios;
}

// A step this broken stops the run: the steps above it would only fail too.
const broken = { 'http_req_failed': 'rate<0.05', 'http_req_duration': 'p(95)<2000' };

export function capacityThresholds() {
  const out = {
    socket_ready: targets.socket_ready,
    socket_dropped: targets.socket_dropped,
    sessions_lost: targets.sessions_lost,
  };
  for (const { step } of steps) {
    for (const { metric, limits } of ux) out[withStep(metric, step)] = limits;
    out[withStep('http_req_failed', step)] = [failedLimit];
    out[withStep('http_reqs', step)] = ['count>=0'];
    for (const [metric, limit] of Object.entries(broken)) {
      const key = withStep(metric, step);
      out[key] = [...(out[key] ?? []), { threshold: limit, abortOnFail: true, delayAbortEval: '30s' }];
    }
  }
  return out;
}

function ms(v) {
  return v === undefined ? '-' : `${Math.round(v)}ms`;
}

function pad(text, width) {
  return String(text).padStart(width);
}

// capacitySummary prints one row per step and the most users whose step,
// and every step below it, met the targets. It saves the rows and k6's
// whole summary under results/.
export function capacitySummary(data) {
  const metric = (name) => data.metrics[name];
  const ran = data.state.testRunDurationMs / 1000;
  const rows = steps.map((s) => {
    const requests = metric(withStep('http_reqs', s.step))?.values.count ?? 0;
    const p95 = {};
    const misses = [];
    for (const { label, metric: name } of ux) {
      const m = metric(withStep(name, s.step));
      p95[label] = m?.values['p(95)'];
      for (const [limit, r] of Object.entries(m?.thresholds ?? {})) {
        if (!r.ok) misses.push(`${label} ${limit}`);
      }
    }
    const failed = metric(withStep('http_req_failed', s.step))?.values.rate ?? 0;
    if (failed >= 0.01) misses.push(`failed ${(failed * 100).toFixed(1)}%`);
    const reached = requests > 0;
    const whole = ran >= s.holdTo;
    // A step the run stopped in was measured only until then.
    const measured = whole ? config.stepHold : Math.max(1, ran - s.holdFrom);
    return {
      step: s.step, users: s.ccu, reqPerSec: requests / measured, p95, failed,
      reached, whole, ok: reached && whole && misses.length === 0, misses,
    };
  });

  let best;
  for (const r of rows) {
    if (!r.ok) break;
    best = r;
  }

  const head = ['step', 'users', 'req/s', ...ux.map((u) => u.label), 'failed', ''];
  const widths = [4, 6, 7, ...ux.map(() => 8), 7];
  const lines = [
    '',
    `Capacity: p95 per step, measured over each ${config.stepHold} s hold (ramps not counted), ${Math.round(config.memberShare * 100)}% signed in`,
    '',
    head.map((h, i) => (i < widths.length ? pad(h, widths[i]) : h)).join('  '),
  ];
  for (const r of rows) {
    const verdict = !r.reached ? 'not reached' : !r.whole ? `cut short ${r.misses.join(', ')}` : r.ok ? 'ok' : r.misses.join(', ');
    const cells = [r.step, r.users, r.reached ? r.reqPerSec.toFixed(1) : '-', ...ux.map((u) => (r.reached ? ms(r.p95[u.label]) : '-')),
      r.reached ? `${(r.failed * 100).toFixed(2)}%` : '-'];
    lines.push([...cells.map((c, i) => pad(c, widths[i])), verdict].join('  '));
  }
  lines.push('');
  lines.push(`Targets: ${ux.map((u) => `${u.label} ${u.limits.join(' ')}`).join(', ')}, failed ${failedLimit}`);
  if (!best) lines.push('No step met every target: run again with lower CCU_STEPS.');
  else if (best === rows[rows.length - 1]) lines.push(`Every step met the targets up to ${best.users} users: add higher CCU_STEPS to find the limit.`);
  else lines.push(`Most concurrent users with every target met: ${best.users} (step ${best.step}, ${best.reqPerSec.toFixed(1)} req/s).`);
  lines.push('');

  const stamp = new Date().toISOString().replace(/[:.]/g, '-');
  const config_ = {
    ccuSteps: config.ccuSteps, stepRamp: config.stepRamp, stepHold: config.stepHold,
    memberShare: config.memberShare, appSockets: config.appSockets, thinkScale: config.thinkScale,
  };
  return {
    stdout: lines.join('\n'),
    [`results/capacity-${stamp}.json`]: JSON.stringify({ config: config_, best: best?.users ?? 0, rows }, null, 2),
    [`results/capacity-${stamp}-k6.json`]: JSON.stringify(data),
  };
}
