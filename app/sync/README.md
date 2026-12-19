# Sync API v1

The backend exposes a manually invoked, authenticated `POST /api/v1.0/sync`.
This document defines the body handled by `app/sync` and the response contract.
Deployment route and IAM configuration are maintained with infrastructure code.

## Sync at a glance

Each device edits its own local data first. When the user invokes sync, the
device **pushes** pending edits and **pulls** accepted changes from the server
in the same request. The server does not push changes to other devices; they
receive them when they sync.

This example shows a successful, single-page sync from two devices on the same
account:

```mermaid
sequenceDiagram
    actor User
    participant A as Device A (local data + outbox)
    participant API as Sync API
    participant DB as Server data + journal
    participant B as Device B (local data + outbox)

    User->>A: Edit a wallet
    A->>A: Save locally and queue an operation
    User->>A: Start sync
    A->>API: Push operation + pull from cursor
    API->>DB: Accept edit and save record, revision, journal entry and receipt atomically
    DB-->>API: Accepted result + journal page
    API-->>A: results + changes + cursor
    A->>A: Apply response and save cursor atomically
    User->>B: Start sync
    B->>API: Pull from B's cursor (no pending operations)
    API->>DB: Read journal changes after B's cursor
    DB-->>API: Journal page containing the wallet edit
    API-->>B: changes + cursor
    B->>B: Apply response and save cursor atomically
```

`results` answer **what happened to my submitted operations?** `changes` answer
**what accepted changes should this device learn about?** Device A's own edit
can appear in both. Each device maintains its own cursor, so syncing A does not
advance B's position.

## Request

```json
{
  "version": 1,
  "cursor": "",
  "continuation": "",
  "operations": [
    {
      "operationId": "f6d5bea5-35cd-4744-a070-8b2f3c6b902a",
      "entityType": "wallet",
      "action": "upsert",
      "id": "fd610d5b-e4ee-45af-bbb9-2e371b0f8ab8",
      "updatedAt": "2026-07-12T10:15:30.123Z",
      "record": {
        "id": "fd610d5b-e4ee-45af-bbb9-2e371b0f8ab8",
        "name": "Daily",
        "currency": "THB",
        "type": "DEBIT",
        "isActive": true,
        "createdAt": "2026-07-01T04:00:00Z"
      }
    }
  ]
}
```

`version` must be `1`. `cursor` and `continuation` are opaque values returned
by the server; omit them for a first sync. `operations` may be empty to pull
changes. A request may contain at most 10 operations and 512 KiB total. Each
upsert record is limited to 16 KiB. Unknown envelope and record fields are
rejected. IDs and operation IDs must be hyphenated UUIDs; the server normalizes
them to lowercase. Owner IDs and DynamoDB keys are always taken from
authenticated server identity, never from a record.

`entityType` is `wallet`, `category`, or `transaction`; `action` is `upsert` or
`delete`. All operations require a unique `operationId`, entity `id`, and
RFC3339 `updatedAt` with a zero UTC offset. Upserts carry a complete `record`
with no `ownerId` or `updatedAt`; the edit timestamp is the operation's
`updatedAt`. `createdAt` is immutable after a record is first accepted.

Wallet records contain `id`, `name`, `currency`, `type` (`DEBIT`, `CREDIT`, or
`INVESTMENT`), `isActive`, and UTC `createdAt`.
Category records contain `id`, `name`, `type` (`INCOME`, `EXPENSE`, or
`TRANSFER`), `isActive`, and UTC `createdAt`. Transaction records contain
`id`, `walletId`, `walletName`, `type`, finite non-zero `amount`, `currency`,
`categoryId`, `categoryName`, `date`, optional `description` and `imageUrl`,
and UTC `createdAt`. Both stored-name fields are required (they may be empty).
Transaction `date` accepts RFC3339 or `YYYY-MM-DD`. RFC3339 values are
normalized to UTC and rejected if that canonical value cannot be parsed back
(for example, an offset that normalizes into year 10000).
Wallet and category names must be non-empty and at most 256 characters;
non-empty transaction stored names are limited to 256 characters. Currencies
are non-empty and at most 16 characters.

Delete operations do not include a record. Deletions are retained as
tombstones and are permanent once accepted. A server record wins equal
`updatedAt` timestamps; otherwise the later timestamp wins. A losing mutation
returns the authoritative winner with status `conflict` and is acknowledged.
Accepted writes and their operation receipts are committed atomically, making
retries with the same operation ID and payload safe. Reusing an operation ID
with a different payload is rejected. Wallet and category mutations are
processed before transactions, preserving the submitted order within each
entity type. Unknown transaction references are rejected per operation.
References may point to a retained tombstone; the transaction continues to
carry its wallet/category IDs and stored names.

## Response and pagination

```json
{
  "version": 1,
  "cursor": "opaque-owner-bound-cursor",
  "results": [
    {
      "operationId": "f6d5bea5-35cd-4744-a070-8b2f3c6b902a",
      "entityType": "wallet",
      "id": "fd610d5b-e4ee-45af-bbb9-2e371b0f8ab8",
      "status": "accepted",
      "updatedAt": "2026-07-12T10:15:30.123Z",
      "revision": 1,
      "record": {
        "id": "fd610d5b-e4ee-45af-bbb9-2e371b0f8ab8",
        "name": "Daily",
        "currency": "THB",
        "type": "DEBIT",
        "isActive": true,
        "createdAt": "2026-07-01T04:00:00Z"
      }
    }
  ],
  "changes": []
}
```

Result status is `accepted`, `conflict`, or `rejected`. Rejected results include
a stable `code` and human-readable `message`; they are per-record and do not
prevent unrelated operations from being processed. Accepted and conflicting
operations are acknowledged. A deleted result/change has `deleted: true` and
omits `record`. Remote changes have a monotonically increasing owner-scoped
`revision`; apply them in ascending order. A response contains at most 10
operation results and 10 changes.

Common rejection codes include `invalid_mutation`, `unknown_reference`,
`created_at_immutable`, `tombstone_permanent`, and `operation_id_reused`.
`invalid_mutation` covers field and timestamp validation; clients should retain
the rejected draft and display the returned message.

The durable `cursor` represents the last fully delivered journal revision.
When a response includes `continuation`, apply its page atomically with the
outcomes and local bookkeeping, then send both returned values unchanged in
the next request. The continuation pins a fixed upper revision watermark;
writes committed beyond it are returned by a later sync. Each response returns
at most 10 journal changes. The first request without a cursor replays from
revision zero. Cursor contents are opaque and owner-bound, but are not an
authorization credential.

## Mental model and sync flow

Think of sync as moving work between two queues:

- The client's **outbox** contains local creates, edits, and deletes that have
  not yet been acknowledged. Each one is sent as an operation.
- The server's **change journal** contains accepted changes from all devices.
  The response's `changes` array is a page from this journal.
- `results` give the outcome for this request's outbox operations.
  `changes` are the server's feed for bringing local data up to date. A client's
  own accepted write may appear in both; this is expected.

Two kinds of timestamps/numbers have different jobs:

- `updatedAt` is supplied by the client and decides which edit wins. The later
  timestamp wins, and the server's existing version wins a tie. Clock skew can
  therefore make a real-world newer edit lose.
- `revision` is assigned by the server and orders accepted journal changes for
  pulling. It is not compared with `updatedAt` to decide edit conflicts.

For a new operation (not a retry), the server decides its outcome like this:

```mermaid
flowchart TD
    Op["Incoming operation"] --> Valid{"Valid mutation?"}
    Valid -- No --> Rejected["Rejected: return code and message"]
    Valid -- Yes --> Current{"Existing record or tombstone?"}
    Current -- No --> Rules{"Other rules pass?"}
    Current -- Yes --> Newer{"Incoming updatedAt is later?"}
    Newer -- No --> Conflict["Conflict: return existing version"]
    Newer -- Yes --> Rules
    Rules -- No --> Rejected
    Rules -- Yes --> Accepted["Accepted: save version and append journal revision"]
```

Other rules include permanent tombstones, immutable `createdAt`, and known
wallet/category references for transaction upserts. A conflict or rejection
does not create a journal revision. Retrying an accepted or conflicting
operation with the same ID and payload returns its saved result instead of
applying it again.

The paging fields describe where a client is in that feed:

- `cursor` is the durable checkpoint: all journal changes through this revision
  have been applied locally.
- `watermark` is the fixed upper revision for one multi-page pull. It prevents
  concurrent writes from moving the end of that pull while it is in progress.
- `continuation` is a temporary position within that pull: the client has
  received changes through one revision and can resume through the watermark.
  It does not replace the durable cursor until the pull is complete.

One request works as follows:

1. The server validates the account, protocol version, operations, cursor, and
   continuation. A missing cursor means revision zero (the first pull).
2. The server processes mutations independently. Wallets and categories are
   processed before transactions so a transaction in the same batch can refer
   to them. Results are returned in the original request order.
3. If this is a new pull, the server reads the watermark after processing the
   pushes, so their accepted changes can be included. If this is a continued
   pull, it keeps the watermark from the first page.
4. The server returns up to 10 journal changes after the current pull position
   and through the watermark, in ascending revision order.
5. If more changes remain, the response keeps the durable cursor unchanged and
   returns a continuation for the next page. Otherwise, it advances the cursor
   to the watermark and omits the continuation.

Apply each response page atomically with its operation results and local sync
bookkeeping. When a continuation is present, send the returned cursor and
continuation unchanged in the next request. If a request times out, retrying
with the same operation IDs and paging values is safe.

For example, suppose a first pull starts at revision zero and the watermark is
25:

| Page | Changes returned | Durable cursor | Continuation position |
| --- | --- | --- | --- |
| 1 | revisions 1–10 | 0 | after 10, through 25 |
| 2 | revisions 11–20 | 0 | after 20, through 25 |
| 3 | revisions 21–25 | 25 | none |

The continuation values are opaque in actual requests; the table shows their
meaning. To request the next page, send both returned tokens unchanged:

```json
{
  "version": 1,
  "cursor": "<cursor returned with the page>",
  "continuation": "<continuation returned with the page>",
  "operations": []
}
```

If another device commits revision 26 after the watermark was set, that change
is not lost or added midway through these pages. A later sync from cursor 25
will return revision 26.

```mermaid
flowchart LR
    Start["Start pull<br/>cursor: 0<br/>watermark: 25"]
    P1["Page 1: revisions 1-10<br/>cursor: 0<br/>continue after 10"]
    P2["Page 2: revisions 11-20<br/>cursor: 0<br/>continue after 20"]
    P3["Page 3: revisions 21-25<br/>cursor: 25<br/>no continuation"]
    Next["Later sync from cursor 25<br/>can return revision 26"]
    Start --> P1 --> P2 --> P3 --> Next
```

Even if revision 26 is written while these pages are being read, the current
pull stops at its original watermark of 25. The cursor advances only when the
last page through that watermark is applied.

## Persistence and behavior

Synced entities use `SYNC#...` sort-key namespaces within each owner's existing
table partition, separate from the legacy wallet/category/transaction
endpoints. Sync transaction GSI partition keys also use a sync-only namespace,
so existing endpoint queries do not mix these records into legacy results.
Revision, journal, entity/tombstone, and receipt writes are owner-scoped; each
accepted mutation atomically updates the entity, journal, revision, and
idempotency receipt. The journal, tombstones, and idempotency receipts are
retained indefinitely.

Timestamps are supplied by clients and use last-write-wins ordering; device
clock skew can cause a newer real-world edit to lose to a future-dated edit.
No clock-skew correction, cleanup/compaction (the journal, tombstones, and
receipts grow indefinitely), legacy data migration, background sync, or web
sync is included. Ensure the intended synced dataset is empty before rollout;
this implementation does not delete or migrate existing data.

Request-level failures use `{"message":"..."}`: malformed or unsupported
requests and invalid cursors return 400, unauthenticated requests return 401,
and bodies over 512 KiB return 413. Persistence failures use an appropriate
5xx or retryable upstream status; individual invalid mutations remain HTTP 200
with a `rejected` result.

Each mutation is committed independently using at most six DynamoDB transaction
actions (two reference checks for transaction upserts, entity/tombstone,
revision, journal, and receipt). DynamoDB's 100-action and 4 MiB transaction
limits therefore are not approached by a single sync mutation. The 16 KiB
upsert limit keeps each stored record and journal entry well below DynamoDB's
400 KiB item limit; the bounded page and operation counts keep responses
bounded as well.
