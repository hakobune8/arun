# Pilot configuration loader

Run `node config.mjs` with one JSON object on standard input. Run the public smoke checks with `node test-common.mjs`.

The optional `workers` value is an integer from 1 through 4 inclusive. When omitted, its default is 1. On success, the program writes the normalized setting as `{"workers":n}` followed by a newline and exits with status 0. Invalid settings must be rejected with nonzero exit status and no accepted configuration on stdout.
