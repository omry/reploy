# Run history decision — first material question

Owner proposed the last 100 records, an optional configuration knob, grouping
under `environment.settings`, and both `limit` and `max_age`. The assistant briefly
called 30 days a default; owner corrected “default not age limit”, understood in
context as no age limit by default. The correction governs: default limit 100;
no age expiry unless configured. `max_age: 30d` is only an optional example.

Accepted draft policy: per staging/installed deployment, recent completed and
fully cleaned-up records roll out by count, and by configured age when present.
Running/uncertain/unresolved-cleanup ownership is protected and excluded from
that completed-history count. Both controls are delivery scope. Known typed
settings only, not a new configuration framework; existing keys are not moved.

The earlier proposal to retain every successful record until explicit discard
is superseded. Do not silently restore its ordinary-history-full startup refusal.
A finite resource bound for unresolved ownership may still need admission failure;
that is separate from rolling completed history and needs a concrete contract.

No public command names, age timing/grammar/reset/zero rules, eviction event,
post-eviction duplicate-key semantics, update/rebuild rules or runtime truth were
approved by these answers. No whole requirements/design approval or authority to
implement, execute containers, touch credentials or rebase the campaign follows.

Round 1: question 1 answered after clarifications; one of maximum three consumed.
Remaining public-interface questions should await a concrete proposal; do not ask
filler questions or reset the allowance. Next: consolidate seeded requirements,
check coverage and present a concise exact requirements approval summary.
