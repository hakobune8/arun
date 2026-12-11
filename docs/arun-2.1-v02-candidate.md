# ARUN 2.1 V-02: 先行候補の接続契約

通常起動の実装と受入候補での確認手順は [WP-02 検証記録](arun-2.1-wp02-local-verification.md#通常起動での索引再構築) を参照。このページは試験用プロファイルを用いた先行候補の記録。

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

## Isolated startup profile and purpose budgets (local evidence)

The in-process boot profile `v02-loopback-only` accepts explicitly trusted
HTTPS certificates and literal loopback addresses only. An explicit profile
is required for the fixture boot; no production or CLI toggle is enabled.
It binds project/generation, different owner/operator roles, the index
version and generation endpoint. The V-02 integration regression uses the
same boot profile across a catalog and ledger reopen. Index building is an
explicit operation in the fixture, not work started automatically on boot.

An original-indexing embedding and a query embedding have separate grants
and spending envelopes. Before the HTTP request the controller checks the
current scoped authority and writes the reservation against the frozen item
or execution. It then rechecks permission. A budget/purpose mismatch makes
no request. An uncertain response or replay after reopen does not resend,
reserve again, or silently reuse the other purpose's allowance. The window
ledger caps aggregate reserved micros and leaves reservations held; a
successful response or token report is not a provider bill.

Fixture counts are: original embeddings 2, query embeddings 2, Qdrant
upserts 2, queries 2, Responses 2 and synthetic GitHub issues created 1.
No real endpoint received requests. The fixture checks the two origin paths
and both presets without using real GitHub permissions. The next gate must
still specify the live launch wiring, pinned versions, separate scoped
credentials and the operator's approved maximum cost, and show how provider
retry, billing attribution and the retained embedding reservations will be
verified. The loopback profile must not be broadened to real endpoints as a
substitute for that gate.

## Isolated connection profile based on `39b9dab`

The Fixture explicitly opens `v02IsolatedProfile` and attaches it to the
existing issue and RFC handlers. The profile binds project generation,
repository and installation IDs, Qdrant origin and collection, LiteLLM
HTTPS endpoints, embedding deployment, and each generation preset, alias,
deployment and budget directory. Count limits and destinations are pinned
with a digest that excludes credentials. Reopening the same window restores
the counters and the existing model ledgers. Each GitHub or Qdrant dispatch
uses a slot even if its outcome is unknown.

| Route | Fixture destination and operation caps | Reserved cost ceiling |
| --- | --- | --- |
| GitHub new Issue | In-process repository 10, installation 20. Eight repository checks, one create and one lookup to reconcile it. | Operation limits only |
| GitHub existing Issue | In-process repository 20, installation 30. Eight repository checks and one read of Issue #1. | Operation limits only |
| Qdrant | Loopback TLS, collection `v02_fixture`. Two upserts and two queries. The fault case explicitly allows a third upsert for recovery. | Operation limits only |
| LiteLLM original and query embeddings | Loopback TLS `/v1/embeddings`, deployment `embed-fixture`. Two calls per purpose, with separate reservations. | 20 and 40 micro-USD respectively |
| LiteLLM generation | Loopback TLS `/v1/responses`. One call each for `fixture/first` and `fixture/second`, with separate protected grant directories. | 3,840 micro-USD per preset |

The combined Fixture model ceiling is **7,740 micro-USD**. These amounts
exercise the reservation and rejection logic using synthetic rates. The
isolated environment's actual routes, credentials, quotas and tariffs are
selected during the #474 decision. GitHub's in-process adapter simulates the
provider, so HTTP, token issuance and application permissions still need
verification in the real test.

The contract regression checks destination and repository denial, per-route
limits across reopen, rejection of an increased limit on a pinned profile,
and rejection of a generation grant with the wrong model or an excessive
call count or cost. It also checks recovery from a failed Qdrant upsert
without another embedding and suppression of resend after a lost embedding
response.

```sh
GOPROXY=off GOSUMDB=off go test -race ./internal/server ./internal/rdad/admission ./internal/rdad \
  -run 'TestWP02V02CandidateFromGitHubFixtureToBoundTLS|TestV02Embedding|TestModelRFC|Test.*Qdrant|TestFinalIssueCreationRecoversWithoutSecondPost' -count=1
```
