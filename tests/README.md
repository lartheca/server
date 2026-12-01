# Tests

Cross-process tests that start `lartheca-engine` and `lartheca` together. `s6_finish_test.sh` checks the container's crash-loop policy. Unit tests live next to the code (`go test ./...`, `cargo test`).
