# Invocation identity decision: settled

Status: settled by owner on 2026-12-10.

The earlier draft proposed a two-step `reploy runs reserve` + `reploy app --run-id`
handshake. The owner asked whether auto-allocating run IDs solves the problem
and approved the single-command direction:

- Keep automatic `run-<16hex>` ID allocation inside `reploy app`. No
  `reploy runs reserve` subcommand.
- Add optional `--run-id-file PATH` on `reploy app`. Before queue admission or
  container creation, Reploy atomically creates `PATH` exclusively (failing if
  `PATH` already exists) and writes `<RUN_ID>\n`.
- This closes both the lost-receipt startup window and late duplicate replay
  after history eviction without abandoned reservations or unbounded tombstones
  in `.reploy/`.
- Ordinary `reploy app` calls without `--run-id-file` keep their existing
  stdout/stderr/exit behavior while still participating in per-deployment run
  history.
