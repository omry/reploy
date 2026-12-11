# Approved requirements amendment

The owner replied “yes” to both recommendations in the round-2 summary:

1. An explicit operator stop-tracking action frees the protected slot and permits
   deployment removal while clearly acknowledging that cleanup is unverified and
   a delayed container might still appear.
2. Settings-only updates may reuse the image through the existing lock/generation
   rebinding path. The owner accepted changed generation and waiting-run retry.

The requirements add this narrow management-retirement exception with bounded
abandoned-unverified terminal evidence, and retain all other ownership, process
truth and admission safeguards. Acknowledged abandonment is eligible for the same
bounded recent terminal history; it is neither automatic expiry of unresolved
management nor verified-cleanup evidence. The default100/no-age knobs remain.

Original approved requirements SHA256:
`92d26ff8010f4cce0927fe7753e4b31d0ea2720daa855a77effbc96058c3d817`.
Amended requirements SHA256:
`8b7cf0c9897b07e192905ba6ae54b961f7e960edac14e0fba48d275606a14db5`.
The old file preimage is retained externally at
a local pre-amendment copy. The existing
requirements sidecar binds the original bytes; it is now stale, not a review of
this amendment. Affected review is requested from the retained Opus reviewer.
No replacement sidecar or completed formal review is claimed.

This is amendment approval, not whole-HLD approval, accepted implementation
inventory, runtime truth or authority to implement.
