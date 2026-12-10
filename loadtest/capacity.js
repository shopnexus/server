// How many concurrent users the stack serves with p95 still within target.
// README.md, "Capacity", says how to run it; no step reaches a paid model.
import exec from 'k6/execution';
import { discover } from './lib/catalog.js';
import { capacityScenarios, capacitySummary, capacityThresholds } from './lib/capacity.js';
import { totalVUs } from './lib/scenarios.js';
import { sessionCount } from './lib/session.js';
import { think } from './lib/think.js';
import { guestVisit } from './journeys/guest.js';
import { memberVisit } from './journeys/member.js';
import { holdSocket } from './journeys/socket.js';

const scenarios = capacityScenarios();

export const options = {
  scenarios,
  thresholds: capacityThresholds(),
  summaryTrendStats: ['avg', 'p(50)', 'p(95)', 'p(99)', 'max'],
  setupTimeout: '2m',
};

export function setup() {
  const needed = totalVUs(scenarios);
  if ((scenarios.member || scenarios.socket) && sessionCount() < needed) {
    exec.test.abort(`the run can have ${needed} VUs and each signed-in VU needs its own session, ` +
      `but there are ${sessionCount()}: go run ./cmd/loadsessions -sessions ${needed}`);
  }
  return discover();
}

// A user online keeps browsing: one visit, a pause, the next.
export function guest(catalog) {
  guestVisit(catalog);
  think(5, 15);
}

export function member(catalog) {
  memberVisit(catalog);
  think(5, 15);
}

export function socket() {
  holdSocket();
}

export function handleSummary(data) {
  return capacitySummary(data);
}
