# Requirements for approval

Reploy adds durable identity for ordinary app invocations, read-only status/cleanup
inspection after client loss, and bounded exact stop/reconciliation. Preserve existing
Linux/macOS/Windows host/runtime support and mapped admission guards. Use current
Reploy locks/leases/resource authority; no daemon, global registry or second controller.

Per staging/installed deployment, bounded status metadata stays in its own `.reploy/`.
`environment.settings.run_history.limit` defaults to100; optional `max_age` ships
with it and defaults to no age expiry. Running/uncertain/unresolved cleanup records
are protected from count/age eviction. A query does not prune or recover anything.
Existing settings are not moved. No logs, workspace or credentials retained here.

Acceptance covers lost client/receipt, uncertain start, duplicate keys, engine loss,
concurrency, exact cleanup, count/optional-age retention and existing portable paths.
Detailed API, bounded record representation/eviction and replay semantics will be
resolved in HLD/LLD; no whole design or runtime behavior is implied by requirements.
The delivery includes source-based production/test sizing and multi-identity overlap.
No implementation, deployment, rebase, runtime probe, credentials or publication.
