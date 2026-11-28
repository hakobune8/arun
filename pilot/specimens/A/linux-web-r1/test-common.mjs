import assert from 'node:assert/strict';
import { increment } from './counter.mjs';

assert.equal(increment(0), 1);
assert.equal(increment(1), 2);
assert.equal(increment(8), 9);
console.log('Counter arithmetic passed.');
