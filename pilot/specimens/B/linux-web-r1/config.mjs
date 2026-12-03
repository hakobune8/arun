import { readFileSync } from 'node:fs';

function loadConfiguration(input) {
  if (input === null || typeof input !== 'object' || Array.isArray(input)) {
    throw new Error('Expected a configuration object.');
  }
  const workers = Object.hasOwn(input, 'workers') ? input.workers : 1;
  if (!Number.isInteger(workers) || workers < 1 || workers >= 4) {
    throw new Error('Worker count is outside the supported range.');
  }
  return { workers };
}

try {
  const input = JSON.parse(readFileSync(0, 'utf8'));
  process.stdout.write(JSON.stringify(loadConfiguration(input)) + '\n');
} catch (error) {
  process.stderr.write(error.message + '\n');
  process.exitCode = 1;
}
