# Personal resources in Agently Core

Architecture proposal for review, 23 November 2026.

## Recommendation

Extend Agently Core’s existing `users` resource provider so a user can create, customize and reopen **any authored AI Studio primitive**, including visual and AI resources. Give personal resources a kind-neutral persistence schema. Preserve each kind’s native definition, validator, references and consumer. A new Studio kind should be representable without a database migration. Enabling its authoring, rendering or execution still requires support for that kind and format in the owning framework.

AI Studio owns shared definitions and publishes them through cohorts. Core’s personal provider owns the user’s saved copies and originals. Existing kind-specific consumers open, render or execute the selected revision. A user can customize a window or skill independently of creating a saved Agent or running a workflow.

## Current implementation

| Question | Evidence in Core | Consequence |
| --- | --- | --- |
| Which resources can a user customize through the personal provider? | `workspace-users` advertises `report` formats 1 and 2 with list, get, create, update, archive and clone. The executor registers a report validator and a reporting store. [Provider](../service/resource/provider/user/reports.go) · [Registration](../app/executor/primitive_reports.go) | Reports are the implemented baseline. The generic URI syntax and Studio’s broader authoring catalog establish no personal write support for another kind. |
| Where are identity and mutation checks? | The user URI helper preserves the canonical owner. The local provider verifies the ingress identity. Report authoring already uses source fingerprints, conditional writes and idempotency keys. [URI](../protocol/resource/user/uri.go) · [Owner](../service/resource/provider/user/owner.go) · [Report authoring](../service/reporting/resource_authoring.go) | Extend the existing provider, gateway and operations. A title, chat message or owner supplied by the client cannot authorize access. |

## Persistence and revision schema

The current SQLite and MySQL baselines contain `report_shared_artifact`. Its owner, kind, reference, lifecycle and version columns are reusable concepts. The payload columns, Go store and serialization are report-specific. The report codec can retain complete definition bytes in a versioned report metadata envelope. Adding a new string value to `kind` would leave other primitives dependent on that codec and its assumptions. [SQLite](../app/store/reporting/schema/sqlite.sql) · [MySQL](../app/store/reporting/schema/mysql.sql) · [Persisted report envelope](../service/reporting/resource_shared_artifact.go)

The following invariants apply to the proposed user-provider tables. The physical schema below makes the storage choice explicit for review.

| Record or relation | Grain and required invariants |
| --- | --- |
| Personal resource | One stable canonical URI per kind, owner and personal ID, scoped to the managing workspace/provider as applicable. Store kind, title, lifecycle, current revision, row etag and timestamps. Two resources may share a title. Canonical owner and URI comparisons must preserve case across supported dialects. |
| Resource revision | One immutable accepted revision per resource. Persist format version, complete native definition or its existing durable asset reference, content fingerprint, parent revision and creation time. Separate the editable head from the immutable revision actually used by a run. Format version, edit revision and row etag have different meanings. |
| Source lineage | For a copy, retain the authorized source provider, URI, source revision and fingerprint with the personal revision. Preserve or reference the source snapshot needed for reset or comparison under the publisher’s copy policy. A resource created from scratch has no upstream lineage. The provider derives provenance from a verified read. |
| Assets and dependencies | Preserve the native authoring representation, including multi-file skills and the source bundle of a visual window. Reuse existing asset storage and manifests when supported. Keep typed references to other resources and record resolved revisions where reproducibility requires them. Share immutable bytes only within the storage owner’s existing access and retention rules. |
| Mutation and run receipts | Reuse existing idempotency and run records. Bind a mutation key to the owner, operation, target and request fingerprint. Record the selected resource URI, revision and fingerprint with the run. Receipts describe what committed and allow readback after a timeout. |

Create the revision, advance the head conditionally and record lineage and replay identity in one store transaction. Concurrent edits against the same head produce one success and one actionable conflict. Commit before notifying consumers. Page metadata by owner, kind and lifecycle with stable ordering. Support exact URI and revision lookup. Fetching one page of titles must not retrieve definition blobs. Reopen and replay tests must exercise SQLite, MySQL and the supported non-SQL stores. For database work, first inspect the consumer’s pinned Datly contracts and native store path. Keep any new DQL and generated bindings under their normal authoring workflow.

**Compatibility and rollout.** Keep existing report URIs, legacy IDs, source manifests, report sections and optimistic-write behavior readable. Pick one authoritative writer for each record throughout rollout. Start by serving the existing report provider and qualifying new kinds against the neutral contract. If reports move physically, migrate bounded batches idempotently, compare owner, lineage and full-definition fingerprints, and verify mixed-version readers and rollback before cutting over. A schema upgrade must also open a database containing existing schedules and personal reports.

## Proposed SQL migration for the personal provider

Apply [Agently schema DDL](agently-schema.sql) once for personal resources and playbook selection together.

Core owns these five tables. The current report codec continues to own existing rows in `report_shared_artifact`. The current `workspace_resources(kind,name,data,updated_at)` key cannot isolate two owners or preserve prior revisions. Run this proposed DDL once in a versioned migration. It uses the same statements on SQLite with foreign keys enabled and MySQL 8 with InnoDB. IDs, canonical URIs and digests use bytewise comparison. Bind binary parameters as bytes on both engines. Digests below are 32 raw SHA-256 bytes; timestamps are UTC. [SQLite host baseline](../internal/script/sqlite/schema.ddl) · [MySQL host baseline](../script/mysql/schema.ddl)

```sql
CREATE TABLE personal_resource (
    resource_id VARBINARY(64) NOT NULL PRIMARY KEY,
    tenant_id VARBINARY(255) NOT NULL,
    account_id VARBINARY(255) NOT NULL,
    workspace_id VARBINARY(255) NOT NULL,
    provider_id VARBINARY(255) NOT NULL,
    owner_id VARBINARY(255) NOT NULL,
    kind VARBINARY(64) NOT NULL,
    canonical_uri TEXT NOT NULL,
    uri_hash BINARY(32) NOT NULL,
    title TEXT NOT NULL,
    lifecycle VARCHAR(16) NOT NULL CHECK (lifecycle IN ('active','archived')),
    head_revision BIGINT NOT NULL CHECK (head_revision >= 1),
    row_etag BIGINT NOT NULL CHECK (row_etag >= 1),
    created_at DATETIME NOT NULL,
    updated_at DATETIME NOT NULL,
    UNIQUE (tenant_id, account_id, workspace_id, provider_id, uri_hash)
);
CREATE INDEX personal_owner_page ON personal_resource
    (tenant_id, account_id, workspace_id, provider_id, owner_id, kind,
     lifecycle, updated_at, resource_id);

CREATE TABLE personal_revision (
    resource_id VARBINARY(64) NOT NULL,
    revision_no BIGINT NOT NULL CHECK (revision_no >= 1),
    parent_revision BIGINT,
    format_version BIGINT NOT NULL CHECK (format_version >= 1),
    definition_bytes LONGBLOB NOT NULL,
    fingerprint BINARY(32) NOT NULL,
    source_provider VARBINARY(255),
    source_uri TEXT,
    source_revision VARBINARY(255),
    source_fingerprint BINARY(32),
    source_snapshot_ref TEXT,
    created_at DATETIME NOT NULL,
    PRIMARY KEY (resource_id, revision_no),
    FOREIGN KEY (resource_id) REFERENCES personal_resource(resource_id),
    FOREIGN KEY (resource_id, parent_revision)
        REFERENCES personal_revision(resource_id, revision_no),
    CHECK ((revision_no = 1 AND parent_revision IS NULL) OR
           (parent_revision IS NOT NULL AND parent_revision = revision_no - 1)),
    CHECK ((source_provider IS NULL AND source_uri IS NULL AND source_revision IS NULL
            AND source_fingerprint IS NULL AND source_snapshot_ref IS NULL) OR
           (source_provider IS NOT NULL AND source_uri IS NOT NULL
            AND source_revision IS NOT NULL AND source_fingerprint IS NOT NULL))
);

CREATE TABLE personal_revision_asset (
    resource_id VARBINARY(64) NOT NULL,
    revision_no BIGINT NOT NULL,
    asset_path VARBINARY(1024) NOT NULL,
    asset_ref TEXT NOT NULL,
    fingerprint BINARY(32) NOT NULL,
    PRIMARY KEY (resource_id, revision_no, asset_path),
    FOREIGN KEY (resource_id, revision_no) REFERENCES personal_revision(resource_id, revision_no)
);

CREATE TABLE personal_revision_dependency (
    resource_id VARBINARY(64) NOT NULL,
    revision_no BIGINT NOT NULL,
    binding_path VARBINARY(1024) NOT NULL,
    target_provider VARBINARY(255) NOT NULL,
    target_kind VARBINARY(64) NOT NULL,
    target_uri TEXT NOT NULL,
    target_uri_hash BINARY(32) NOT NULL,
    target_revision VARBINARY(255),
    target_fingerprint BINARY(32),
    PRIMARY KEY (resource_id, revision_no, binding_path),
    FOREIGN KEY (resource_id, revision_no) REFERENCES personal_revision(resource_id, revision_no),
    CHECK ((target_revision IS NULL) = (target_fingerprint IS NULL))
);
CREATE INDEX personal_dependency_target ON personal_revision_dependency
    (target_provider, target_uri_hash, resource_id, revision_no);

CREATE TABLE personal_mutation_receipt (
    request_scope BINARY(32) NOT NULL,
    request_key VARBINARY(512) NOT NULL,
    request_hash BINARY(32) NOT NULL,
    resource_id VARBINARY(64) NOT NULL,
    revision_no BIGINT NOT NULL,
    result_etag BIGINT NOT NULL,
    result_bytes LONGBLOB NOT NULL,
    committed_at DATETIME NOT NULL,
    PRIMARY KEY (request_scope, request_key),
    FOREIGN KEY (resource_id, revision_no) REFERENCES personal_revision(resource_id, revision_no)
);
```

**Lookup and writes.** Hash the canonical URI bytes and compare the stored URI on an exact hit. The provider verifies its owner segment against the authenticated subject. For a provider with no account dimension use its documented unscoped identifier consistently. Never drop an account dimension that the host supplied. The listing index supports keyset pagination on `(updated_at,resource_id)` with preceding fields fixed.

The create transaction inserts the head at revision 1, its revision, and any asset/dependency rows. The update transaction conditionally advances the head using resource ID, expected etag and previous revision, then inserts the new immutable rows. Roll back the entire transaction on a zero-row update or any insertion failure. A lifecycle-only edit increments the etag and can keep the same content revision. A circular head-to-revision FK would prevent the first insert on MySQL; the single writer must enforce head existence before commit. Assets point at immutable versions in the existing store. Stage and verify them before committing references; retain them while a revision can be reopened. Retain a reset snapshot only when the source policy permits it.

For keyed operations, derive `request_scope` from a canonical length-delimited tuple of tenant, account, workspace, provider, verified owner, operation and target identity (use the stable client target or creation namespace for allocation). Include the full request in `request_hash`. Insert the receipt in the same transaction and retain it through the retry window. A racing duplicate rolls back, rereads the winning receipt, compares hashes and returns the recorded result or conflict. Existing report receipt behavior remains in its adapter until migration. A consumer records its selected revision in its own execution receipt; the playbook and workflow proposals specify those columns. No business authorization is inferred from a database key.

**DDL verification.** Applied the DDL over both Core SQL baselines using SQLite 3.53.4 and MySQL 8.0.39. Both accepted the same URI in different accounts, rejected a duplicate in the same scope, and rejected a revision with a missing parent.

## Native authoring for visual and AI resources

Use the producer’s registered schemas and the pinned consumer’s kind/format capabilities to build a **versioned coverage matrix**. Record create-from-scratch, copy, read, update, archive, reset, native validation, dependency resolution and the consumer action for each combination. Identify which assets are standalone roots, embedded dependencies or authoring/control objects. An embedded dialog must be customizable through its owning composition when that is its delivery contract. For an administrative resource, preserve its management authority and record which operations a personal namespace is entitled to perform. This inventory is the criterion for claiming support for all Studio resources.

| Representative resources | What qualifies the implementation |
| --- | --- |
| Playbooks, prompts, skills, knowledge, starter tasks and evaluations | Round-trip role order, authored text, references and supporting files. Editing playbook text must regenerate and validate the effective profile with the owning compiler. Confirm the running agent observes the edit. Exercise native skill loading, knowledge retrieval or evaluation for the corresponding kind. |
| Windows, templates, dialogs, navigation, styles, feeds, tool feeds and reports | Preserve editable source and references. Open the personal resource in its normal Forge or Agently consumer after restart. Verify inherited layout, personal edits, actions, nested resources and existing report behavior. |
| Datasources, lookups, bundles, MCP declarations and other registered kinds | Preserve the native schema and bindings. Resolve the actual dependency through its provider. Exercise the relevant lookup, read, composition or management boundary. Personal configuration can reference an authorized connection. Credentials and execution grants stay with the connection or policy owner. |

Register supported operations using the existing `workspace-users` registration and primitive authoring facade. Select the native validator and consumer by the advertised kind and format. A generic persistence layer may retain a format ahead of consumer support. Return the capability state explicitly and advertise execution only after a native consumer test passes. Preserve extensions and source files through a read/edit/write cycle according to the kind’s own compatibility rules.

## Identity, selection and edits

1. **Use a published resource.** Resolve its exact URI through the shared gateway under the current caller. Opening, rendering or running it has no save side effect.
2. **Create or customize.** Allocate a stable personal URI using the verified owner, for example `playbook://users/owner-42/weekly-review-a`. For an original, validate the authored definition. For a copy, read the selected authorized source, apply edits in memory, validate the effective definition and commit the personal revision with its source lineage. Offer multiple copies when the user wants different setups.
3. **Edit and reset.** Chat and visual controls submit to the same update operation with the expected revision or fingerprint. Save a complete, validated effective revision and its explicit references. A published update makes a newer source available for comparison. Applying it is an explicit edit to the personal resource. Reset to the original snapshot and adopt the latest authorized source are separate operations.
4. **Resolve dependencies.** Personalizing a window need not duplicate every datasource or playbook it references. Keep explicit source references by default. When the user customizes a dependency for this setup, bind that personal URI in a new parent revision. Use the native loader’s dependency traversal, validation and invalidation. Detect unresolved references and cycles using the owning framework’s existing rules.
5. **Preserve authorization.** Personal ownership permits editing within the user namespace. Publisher rules govern copying and continued source access. A referenced protected resource, data scope or tool must be authorized by its owner when used. Define and test the effect of upstream revocation on a retained copy according to the source contract. Retained fingerprints cannot act as credentials, and instruction edits cannot grant write access.

For account-bound resources, obtain the active account from verified host context and apply it throughout discovery, copy, save, dependency reads and execution. Test switching accounts for the same subject, including cached listings and exact URI reads. Group membership and assignment remain with the host’s account directory and authorization provider.

## Implementation sequence and exit criteria

| Phase | Owner and work | Evidence required to advance |
| --- | --- | --- |
| 1. Inventory and baseline | Core and Studio maintainers compare actual provider kind/format declarations, supported consumers and version pins. Trace a personal report through the gateway, storage, reopen and rendering. Measure a shared playbook and a composed visual resource through their normal entry points. | Reviewed coverage matrix, storage reuse decision, historical fixture and measured cold/warm baselines. |
| 2. General personal authoring | Core storage and the existing user provider implement the neutral schema, revision handling, lineage and per-kind admission. Exercise both original creation and a copy with edits. | Round-trip one AI and one visual primitive with exact source, replay after restart, cross-owner isolation, concurrent edits and report compatibility. |
| 3. Native chat and visual consumption | Core resolves personal playbooks through its current reader and activation path. Agently and Forge resolve a personal window and a referenced dependency through the current gateway. | An edit from chat is visible in Controls and vice versa. Two same-name resources remain independent. A personal window renders its own edit and reads only authorized data. |
| 4. Complete kind coverage | Studio, Core and Forge qualify every remaining registered kind and supported format, including composed dependencies and mixed personal/published references. | Publish the tested capability matrix with remaining gaps until every required operation and native consumer is qualified. Adding another supported kind exercises the same schema. |

## Performance, failure handling and release qualification

Prepare kind metadata, codecs and dependency indexes at startup or on relevant change through the existing registry and notification paths. Cache immutable definitions by provider, revision and fingerprint within the established authority scope. Scope owner lists, personal bindings and access decisions to their proper user and lifetime. A save invalidates the changed head, affected dependents and relevant list entries. Unrelated users and unrelated resources should keep warm entries.

Measure exact reads, paged lists, source retrieval, validation, asset I/O, commit, notification and native consumer load on the same cold and warm fixtures. Include large source bundles, concurrent edits, access revocation and unrelated owners. Record round trips and bytes fetched as well as latency.

Exercise conflicts, cancellation, denied scope, unsupported formats and unavailable dependencies through HTTP/MCP and the consuming UI. Compare deployed and local pins, formats, identity scope, store dialect and scale before rollout. Verify an intended user can reopen the saved resource after restart and can still open a pre-migration report.

## Dependent proposals

My Agents uses a personal playbook URI as its saved identity. The first workflow release can use a published Studio definition directly. Personal workflow customization becomes available once its kind and format pass the same authoring and consumer checks. [Playbook-backed agents](agents-playbook.md) · [Workflow primitive](../../../viant-internal/aistudio/propsed/workflow.md)
