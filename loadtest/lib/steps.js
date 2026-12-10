import exec from 'k6/execution';

// The steps of a capacity run, empty in other runs. Each step ramps to its
// users, then holds them; only the hold is measured.
let steps = [];

// useSteps sets the steps from the users of each and the seconds each ramps
// and holds, and returns them with their times from the run's start.
export function useSteps(users, ramp, hold) {
  let t = 0;
  steps = users.map((ccu, i) => {
    const holdFrom = t + ramp;
    t = holdFrom + hold;
    return { step: i + 1, ccu, holdFrom, holdTo: t };
  });
  return steps;
}

// stepTags tags a sample with the step whose hold it falls in, or ramp.
// Outside a scenario (setup) and outside capacity runs it adds nothing.
export function stepTags() {
  if (steps.length === 0) return {};
  let started;
  try {
    started = exec.scenario.startTime;
  } catch (_) {
    return {};
  }
  if (!started) return {};
  const s = (Date.now() - started) / 1000;
  const hit = steps.find((x) => s >= x.holdFrom && s < x.holdTo);
  return { step: hit ? String(hit.step) : 'ramp' };
}
