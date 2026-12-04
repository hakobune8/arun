# ARUN 2.1 V-02 candidate: local connection-contract evidence

Decision record: [#474](https://github.com/hakobune8/arun/issues/474).
Baseline fixture result: [#477](https://github.com/hakobune8/arun/issues/477#issuecomment-7406834740).
This is a single-controller, synthetic-data verification change. It does not
turn on live WP-02 adapters or grant any participant permission to use them.

## Evidence at the local boundary

- An operator-owned catalog persists original approval/revocation, preset
  issuance/revocation, pending selection, and change history. Linux/macOS
  hold one exclusive writer, publish the snapshot atomically, and refuse
  missing/corrupt initialized storage. Reopen both the server and catalog to
  confirm the admitted version stays pinned and revocation remains effective.
- The Qdrant HTTPS adapter is bound to one pre-provisioned collection and
  configuration. It queries only exact allowed tuples of project, generation,
  document, version and chunk. It requests metadata only, rejects foreign
  results and leaves the original-read verification in the Controller.
- The generation grant explicitly binds the admission and the index config,
  the HTTPS endpoint, resolved deployment and the selected cost ceiling.
  It uses the existing protected ledger and dispatch receipt. Inspection
  need not reload original content or make an outbound request. A lost
  response leaves one reservation with no automatic resend.
- Two synthetic GitHub intake paths use the persistent catalog and distinct
  presets against loopback TLS fixtures for embeddings, Qdrant and Responses.
  The case ends at the real Web decision handler. A synthetic independent
  bill in a separate focused test rejects a wrong completion ID, then clears
  the held reservation with matching evidence; repeating the reconciliation
  does not dispatch again. The loopback embedding drives the protocol test
  only and is not a live-use grant or real billing evidence.

## Gate for live execution

**Do not start the paid/real V-02 run with this local result alone.** The
normal application bootstrap does not enable the WP-02 catalog/index
configuration. A real candidate still needs explicit per-project role binding,
approved original storage, the installed service versions and grants, and
separate durable purpose/budget/unknown-cost handling for live embedding
calls (both indexing and querying). The local catalog is not a replacement
for WP-01 evidence storage or a shared/recoverable deployment ledger.

Before the isolated run, name the candidate/configuration and pre-provisioned
collection, test private repositories and users, OAuth/call permissions,
provider and bounded trial spend, slot and teardown owner. Confirm that the
model operator can prove route, no unexpected retries/fallback, and the
business-level billing correlation; otherwise classify missing charges as
unknown and preserve reservations. See
[V-02 and IP §5](https://github.com/hakobune8/arun/blob/6acd5cba5c4e9c2f9e814ec3dc7f5104b06609b9/docs/arun-2.1-ip-v0.2.md#L101).
Protocol references: [Qdrant Query Points](https://api.qdrant.tech/api-reference/search/query-points)
and [LiteLLM embeddings](https://docs.litellm.ai/docs/embedding/supported_embedding).
