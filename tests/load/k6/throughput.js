// Finds how many workflows per second a deployment runs: it triggers one workflow at a fixed rate, one
// rate after the other, and does not slow down when the engine does. See docs/CAPACITY.md.
//
//   k6 run -e BASE_URL=http://localhost:9090 -e WORKFLOW=short -e RATES=10,20,40 tests/load/k6/throughput.js
//
// API_KEY  key with the scope write, when the engine asks for one
// STEP     seconds at each rate (120)
// REST     seconds between two rates, for the engine to end what is open (30)
//
// It starts thousands of runs, so never point it at a server in use. Every accepted run is printed
// as "accepted <rate> <id>": save them with --console-output to check each one afterwards.
import http from "k6/http";
import { check, sleep } from "k6";
import exec from "k6/execution";
import { Counter, Trend } from "k6/metrics";

const base = __ENV.BASE_URL || "http://localhost:9090";
const workflow = __ENV.WORKFLOW || "short";
const rates = (__ENV.RATES || "10,20,40").split(",").map(Number);
const step = Number(__ENV.STEP || 120);
const rest = Number(__ENV.REST || 30);
const definition = JSON.parse(open(`../workflows/${workflow}.json`));

const headers = { "Content-Type": "application/json" };
if (__ENV.API_KEY) headers.Authorization = `Bearer ${__ENV.API_KEY}`;

// A few runs per second are followed to their end. All of them would be a load of its own.
const followedPerSecond = 2;
const giveUpAfter = 60;

const accepted = new Counter("runs_accepted");
const refused = new Counter("runs_refused");
const late = new Counter("runs_late");
const runTime = new Trend("run_time", true);

const scenarios = {};
const thresholds = {};
rates.forEach((rate, i) => {
  scenarios[`rate_${rate}`] = {
    executor: "constant-arrival-rate",
    rate,
    timeUnit: "1s",
    duration: `${step}s`,
    startTime: `${i * (step + rest)}s`,
    gracefulStop: `${rest}s`,
    preAllocatedVUs: Math.max(20, rate * 2),
    maxVUs: Math.max(100, rate * 10),
    env: { RATE: String(rate) },
    tags: { rate: String(rate) },
  };
  // Without a threshold k6 does not report a metric per rate.
  for (const metric of ["run_time", "http_req_duration"]) {
    thresholds[`${metric}{rate:${rate}}`] = ["max>=0"];
  }
  for (const metric of ["runs_accepted", "runs_refused", "runs_late", "dropped_iterations"]) {
    thresholds[`${metric}{rate:${rate}}`] = ["count>=0"];
  }
});

export const options = {
  scenarios,
  thresholds,
  summaryTrendStats: ["count", "med", "p(95)", "p(99)", "max"],
};

export function setup() {
  const res = http.put(`${base}/v1/schemas/${definition.id}`, JSON.stringify(definition), { headers });
  if (res.status !== 200) throw new Error(`save the workflow: ${res.status} ${res.body}`);
}

export default function () {
  const start = Date.now();
  const res = http.post(`${base}/v1/workflows/trigger`, JSON.stringify({ schemaID: definition.id }), {
    headers,
    tags: { name: "trigger" },
  });
  if (!check(res, { "run accepted": (r) => r.status === 200 })) {
    refused.add(1);
    console.log(`refused ${__ENV.RATE} ${res.status} ${res.error}`);
    return;
  }
  accepted.add(1);
  const id = res.json("workflowId");
  console.log(`accepted ${__ENV.RATE} ${id}`);

  const followEvery = Math.max(1, Math.round(Number(__ENV.RATE) / followedPerSecond));
  if (exec.scenario.iterationInTest % followEvery === 0) follow(id, start);
}

// follow measures from the trigger to the stored end. It asks less often the longer a run takes, so a
// slow engine does not get more requests.
function follow(id, start) {
  for (;;) {
    const age = (Date.now() - start) / 1000;
    if (age > giveUpAfter) {
      late.add(1);
      return;
    }
    sleep(Math.max(0.05, age / 10));
    const res = http.get(`${base}/v1/workflows/${id}`, { headers, tags: { name: "status" } });
    if (res.status === 200 && res.json("status") === "finished") {
      runTime.add(Date.now() - start);
      return;
    }
  }
}
