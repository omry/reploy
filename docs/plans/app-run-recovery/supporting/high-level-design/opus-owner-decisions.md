# Owner decisions after Opus review

Owner response on 2026-12-10:

1. M1: selected 1a. Preserve automatic recovery of orphaned ordinary app
   containers on the next mutating operation. Upgrade cleanup to verify the
   pinned endpoint, exact ownership and absence, and retain client-lease-lost
   observations. Read-only inspection/listing must not perform that recovery.
2. M3: selected 2a ("2a is reasonable"). Exclude environment.settings from
   build identity; normalize explicit defaults to the absent representation.
   Implement the narrow operational-settings boundary without dropping other
   blueprint fields from identity.
3. M7: selected 3b ("3b"). Remove --rm from ordinary app containers. Reploy
   records engine-reported exit facts before explicit verified removal. A stopped
   container may remain after client loss until a mutating operation cleans it up.
   This does not promise that a running orphan completes naturally: decision 1a
   still applies, and forced termination is reported as such.

These are design decisions only. No implementation or runtime probes are
approved. The HLD and engineering plan still need revision and follow-up review;
this record does not claim either is complete or approved.

## Round-2 decisions approved

Owner reply: “yes” to the two concrete recommendations: (1) explicit exact-run
stop-tracking with acknowledgement of unverified cleanup, releasing capacity and
permitting removal while a delayed container may still appear; (2) avoid an image
rebuild using existing reuse/rebind, allowing lock/generation changes and queued
invocation cancellation/retry. These supersede the prior permanently protected
uncertain-create limitation and ambiguous unchanged-generation interpretation.

The management-release exception requires an amended requirements contract, not
a claim of verified cleanup. Its CLI/schema details are part of the current HLD
proposal, still subject to complete HLD approval. All other prior approved
requirements and 1a/2a/3b direction remain. No implementation is authorized.
