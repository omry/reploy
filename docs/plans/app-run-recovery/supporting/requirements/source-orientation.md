# Current source orientation

Inspected at main e84d2fa35acffe2637db1d5fb113cd4ba7b2ad9e; no runtime tests.
The ordinary app path owns its queue lease, generation and exact container plan.
It creates/records while locked, releases for execution and reacquires for completion.
The public runs CLI offers list/stop and retains only active/waiting entries.
Listing invokes recovery; recovery can move abandoned resources into retained cleanup
and defer removal. Absent scheduling entry is not a settled/removed observation.

Reuse existing lifecycle authority; specify only the missing durable correlation,
read-only exact observation and bounded stop postconditions. Pin engine/container
ownership privately; expose only intentional public facts. New IDs never bypass
existing unmapped/mapped or deployment admission guards. A new generic status engine,
controller, native agent abstraction or second Docker authority is unnecessary.

Owner correction: preserve Reploy's existing portable host/runtime support. The
earlier Linux/Docker-only suggestion incorrectly transferred a consumer's initial
qualification target into a core-feature limitation; it is withdrawn. README lists
Linux Docker Engine, macOS Docker-compatible and Windows Docker Desktop. The native
CI targets are Linux/macOS/Windows on amd64/arm64, with Windows smoke currently
skipping Docker. That is a coverage limitation to account for, not permission to
omit Windows feature support. Reuse shared logic and existing lock/boot/engine
adapters. Include actual native qualification needs in sizing; do not present
cross-compilation as proof. Existing experimental Podman limitations do not
become a promise to deliver a new backend. Mapped execution remains separately gated.
Terminal record retention and new public selectors are HLD decisions, not presumed
settled by the earlier consumer proposal. Exact details still need owner acceptance.
