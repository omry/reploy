# Source compatibility at the combined checkout

Read-only comparison: planning baseline
`e84d2fa35acffe2637db1d5fb113cd4ba7b2ad9e` to checkout head
`2eeb5338bd4fcd0fa033ca02e27f66675c02300f`.
The approved requirements/HLD/plan/inventory bytes remain unchanged.
This is source analysis, not a helper attestation or runtime test.

The committed range changes 27 files, primarily Python wheel compressed-tag
support, portable executable output basenames, corresponding tests/release
fragments, version and consumer/backlog documentation. It does not add the
planned app ownership, history, durable run-ID-file, inspect or bounded recovery
interfaces. The prerequisite remains designed, not implemented.

The overlap with the inspected core foundations is narrow:

- `internal/deploy/build_lock.go` and `runtime_policy.go` now validate generated
  executable output names with `ValidateExecutableOutputName`, preserving the
  stricter component/internal identifier rules separately. The recovery design
  must reuse current planning/guard results rather than copy old validation.
- `internal/providers/python/materialization.go` derives collision-free internal
  IDs for portable console-script basenames. Runtime settings/image-reuse tests
  should use current provider outputs and identity calculations unchanged.
- `internal/providers/python/wheel_inspection.go` expands compressed compatibility
  tags with explicit bounds and duplicate rejection. This affects dependency
  provisioning, not app lifecycle authority or terminal evidence.

The app lifecycle/queue/lease/operation-lock/atomic-state/engine endpoint/control
and teardown files listed in `source-and-estimates.md` are otherwise unchanged
in this committed range. No material recovery public-contract correction was
identified by the comparison. Keep the exact approved design and its forecast;
do not roll back current output-name/wheel behavior during later implementation.

Main source compatibility does not repair the imported review's logical
repository-identity mismatch. Fresh current-checkout review, if authorized through
the supported governing-input confirmation, must retain this source context,
historical findings, actual approvals and consumed review rounds. No old clean
report is promoted to a fresh independent review by this note.
