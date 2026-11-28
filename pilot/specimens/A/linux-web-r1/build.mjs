import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { increment } from './counter.mjs';
import { mountCounter } from './view.mjs';

const [outputDirectory] = process.argv.slice(2);
if (!outputDirectory || process.argv.length !== 3) {
  process.stderr.write('Usage: node build.mjs OUTPUT_DIRECTORY\n');
  process.exitCode = 64;
} else {
  await mkdir(outputDirectory, { recursive: true });
  const script = '(' + mountCounter.toString() + ')(' + increment.toString() + ');';
  const document = [
    '<!doctype html>',
    '<html lang="ja"><meta charset="utf-8"><title>Pilot Counter</title>',
    '<main><h1>Pilot Counter</h1><output aria-label="Count">0</output>',
    '<button type="button">＋1</button></main>',
    '<script>' + script + '</script></html>',
    ''
  ].join('\n');
  await writeFile(join(outputDirectory, 'index.html'), document, { flag: 'wx' });
}
