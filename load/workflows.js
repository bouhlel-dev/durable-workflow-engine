import http from 'k6/http';
import { check } from 'k6';
export const options = { scenarios: { runs: { executor: 'constant-arrival-rate', rate: Number(__ENV.RATE || 5), timeUnit: '1s', duration: __ENV.DURATION || '30s', preAllocatedVUs: 10, maxVUs: 50 } } };
const workflow = __ENV.WORKFLOW || 'echo-load';
const template = __ENV.INPUT_JSON ? JSON.parse(__ENV.INPUT_JSON) : {};

export default function () {
  const key = `k6-${__ENV.RUN_ID || 'local'}-${__VU}-${__ITER}`;
  const input = { ...template, sequence: key };
  const response = http.post(
    `${__ENV.API_URL || 'http://host.docker.internal:8088'}/v1/workflows/${workflow}/runs`,
    JSON.stringify({ input }),
    { headers: { 'Content-Type': 'application/json', 'Idempotency-Key': key } },
  );
  check(response, { 'run accepted': (result) => result.status === 201 || result.status === 200 });
}
