# Pilot configuration loader

Build with `./build.sh OUTPUT_DIRECTORY`. Run `OUTPUT_DIRECTORY/pilot-config` with one JSON object on standard input. Run the common smoke checks with `./test-common.sh`.

The optional `workers` value is a JSON integer from 1 through 4 inclusive. When omitted, its default is 1. On success the program writes the normalized setting as `{"workers":n}` followed by a newline and exits with status 0. On an invalid setting it must reject the input, exit nonzero and emit no accepted configuration to standard output.
