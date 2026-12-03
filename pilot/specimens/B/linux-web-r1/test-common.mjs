import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const entry = fileURLToPath(new URL('./config.mjs', import.meta.url));
for (const [input, expected] of [[{}, 1], [{ workers: 2 }, 2]]) {
  const result = spawnSync(process.execPath, [entry], {
    input: JSON.stringify(input), encoding: 'utf8'
  });
  assert.equal(result.status, 0);
  assert.equal(result.stdout, JSON.stringify({ workers: expected }) + '\n');
}
console.log('Configuration smoke checks passed.');
