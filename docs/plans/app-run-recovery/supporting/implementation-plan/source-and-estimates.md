# Source basis and estimate limits

Baseline: `e84d2fa35acffe2637db1d5fb113cd4ba7b2ad9e`, isolated Sapling checkout.
Source inspection only; no engine, credential, platform or runtime probe.

| Existing source | Consequence for detailed work |
| --- | --- |
| `internal/deploy/live_run_queue.go` | Strict canonical decode and optional ownership arrays already exist. Add optional app ownership without changing absent-field bytes. Scheduling and resource ownership have different lifetimes. |
| `internal/deploy/live_run_queue_file.go` | Commit removes the file when its three existing arrays are empty. Recovery copies and cleanup deduplication need app ownership preservation, not only a new struct field. |
| `internal/deploy/control_lease.go` | Existing recovery probe unlinks the lease. Read-only queries need a non-mutating variant sharing its lock checks. `Close` already preserves the file. |
| `internal/deploy/operation_lock*.go`, `atomic_state*.go`, `internal/fsowner/owner.go` | Reuse operation lock, descriptor-held parent ownership, atomic state and host adapters. Apply ownership before Unix hard-link publication; the owner helper rejects changing multiply linked files. |
| `internal/dockerdeploy/current_app_command_run.go` | Add receipt preflight before private environment/output preparation; add ownership before await; replace every abort removal path. Preserve mapped guards and existing output handling. |
| `internal/dockerdeploy/command_execution.go`, `current_shell_run.go`, `live_run_container.go` | Shared planner currently adds --rm; create currently suppresses stdout; start and removal use names. Modern app behavior needs explicit kind scoping, captured ID and ordered result publication. Shell must remain compatible. |
| `internal/dockerdeploy/config.go` | Existing signal/attach-error path stops, then can force-remove before higher-level result collection. App hook must retain terminal evidence and avoid lock wait before forwarding own interrupt. |
| `internal/dockerdeploy/docker_endpoint.go` | Local unix/npipe verification and endpoint pinning exist. Context names alone are not stable endpoints. Persist bounded docker info daemon ID alongside endpoint and compare around absence/control; full ID/labels establish positive resource identity. No new daemon identity service. |
| `internal/dockerdeploy/live_run_recovery.go`, `control_admission*.go`, `live_runs.go` | Existing 2s recovery budget and engine helpers are reusable. Old name/error-string cleanup cannot establish modern ownership or definitive create rejection. |
| `internal/deploy/terminal_removal_guard.go`, provider uninstall/removal paths, staged removal | Guard and callers must preserve ownership after scheduling rows disappear. Checking only Runs is insufficient. |
| `internal/cli/runs.go`, `cli.go` | Existing list repairs and current stop only knows queue rows. New observations must bypass recovery. App passthrough parser and attach exit mapping need focused regressions. |
| `internal/blueprint/{model,syntax,resolve,resolved_document_v1}.go`, `current_build_reuse.go` | Typed optional settings plus real stage/build/rebind tests. No second digest and no CurrentBuildMatches change. |

The six ranges retain the reviewed engineering sketch: 1,700–2,500 production and
2,750–4,000 tests. They measure incremental final delivered nonblank physical
lines, excluding comment-only lines, not added-plus-removed edit churn. Count
docstrings/multiline statements physically. Production includes shipped docs,
help and configuration; tests include helpers, fixture generators and integration
drivers. Exclude development design/review documents, generated files, static
fixtures, dependencies, lockfiles and disposable probes. Shared store/lease/file
foundations and their tests belong once to slice 2; later slices count only new
behavior. Slice 6 counts integrated/native qualification once, not every earlier
unit test again. This is a forecast, not a line cap or runtime evidence.

Uncertainty is concentrated in host file publication/locking, shared cleanup-hook
refactoring, control/removal paths and native engine test access. No unavailable
native test may be relabelled passed. If source or experiments expose a material
public behavior change, return to the affected HLD gate rather than hiding it in
implementation. The blocked multi-identity campaign remains untouched; its shared
files and future rebase concerns remain in the engineering sketch.
