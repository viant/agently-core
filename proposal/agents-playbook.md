# Playbook-backed agents

Architecture proposal for review, 23 November 2026.

## Recommendation

Use a **personal playbook as the saved setup** behind the product term *Agent*. Its canonical URI is the identity used by My Agents, chat, schedules and activity. The existing runtime agent runs it. Choosing a published playbook for a one-off request needs no personal resource. Saving a named setup, even one with only different input bindings, creates a personal playbook. A separate agent-instance table, a runtime agent deployment per user and a second approval queue would duplicate existing responsibilities.

For example, a user can save a shared weekly-review playbook twice, once for each of two portfolios. Each copy has a stable URI, editable title and its own scope. One can run on demand and the other on a schedule. A personal window can show either setup by binding the appropriate URI. A report or window customized on its own also works independently of My Agents.

The shared personal-resource provider supplies creation, source lineage, conditional updates, immutable revision lookup and authorization. The first dependency for My Agents is a personal playbook that can be reopened and activated through the existing reader. A personal window provides an independent visual test of that provider. [Personal resources proposal](personal-resources.md)

## Existing runtime contracts

| Question | Evidence in Core | Consequence |
| --- | --- | --- |
| Can an existing agent use a published playbook? | Core decodes the published document/profile envelope. `QueryInput.PlaybookId` selects a profile. Activation matches declared tools against caller-visible tools for the turn. [Decoder](../service/resource/published_authored.go) · [Query](../service/agent/query.go) · [Activation](../service/agent/playbook_activation.go) | Reuse the query and activation path for the personal URI. Keep the separate `agent` resource kind for genuine runtime definitions. |
| Can a schedule select the personal playbook today? | The schedule carries `AgentRef`, creator, timing and prompt fields. `scheduleQueryInput` sets `AgentID` and the query but does not set `PlaybookId`. [Schedule](../service/scheduler/schedule.go) · [Invocation](../service/scheduler/service_runs.go) | Carry an optional structured playbook selection through storage, APIs and the scheduler-to-query binding. Existing prompt-only schedules retain their behavior. |

## Saved configuration and execution

The personal playbook holds the authored job, declared inputs, saved input bindings, title and references to relevant resources. Use the publisher’s typed input contract for coverage and business context. If playbooks lack a suitable binding contract, extend the native envelope with an optional, versioned field after proving the gap. Keep producer-specific field definitions in the authored resource. My Agents lists personal playbooks designated for that experience through supported metadata. Renaming a setup changes its title. Identical titles still resolve to independent URIs.

The scheduler owns cadence, time zone, enabled state, first slot and next run. Keep `AgentRef` pointing to the real runtime agent. Bind the personal playbook URI to the schedule and pass it into the existing `PlaybookId` selection. A new check resolves the current personal revision at admission and records it. A retry or resumed run uses its recorded revision and rechecks current authorization. A concurrent edit affects the next newly admitted check. Link conversations and activity by the personal URI and run ID. Reopening chat, starting a new chat and visiting a past run must preserve which setup and revision the user is viewing.

Saving a playbook and enabling a schedule have distinct outcomes. If scheduling fails after a save, return the personal URI and the scheduling error. Retrying should enable the same setup. Show the next check only after reading the confirmed slot. Preserve the configured daily presets and time zone, including daylight-saving transitions. Pause blocks new admissions and makes in-flight work visible. Archive prevents new invocations and retains authorized history.

The application owns findings, proposal versions, change execution and outcome evidence. Link those records to the playbook revision and run. A single approval must bind the exact reviewed proposal and selected values. A durable decision can precede application, settings readback and subsequent outcome verification. Reconcile an ambiguous write before retry. Permission to customize a resource supplies no standing permission to change business data.

## Proposed SQL migration for My Agents

The [Agently schema DDL](agently-schema.sql) includes both the personal-resource prerequisite and the playbook columns. Apply that single migration to the Core database.

**Saved setup.** Reuse the user provider’s `personal_resource` head, immutable `personal_revision`, and its asset, dependency and receipt tables. A setup is one row with `kind=playbook`. The definition bytes own declared inputs and saved values. An ordinary playbook becomes visible in My Agents when the user saves it for that purpose. Use a nullable indexed collection discriminator so a list page can be read without decoding playbook bodies. Apply the [personal-provider migration](personal-resources.md#proposed-sql-migration-for-the-personal-provider) first.

**Invocation.** Add the following optional fields to Core’s existing SQL stores. These statements work on SQLite and MySQL 8. Binary identifiers and digests are bound as bytes. `playbook_scope` is the SHA-256 of the length-delimited verified tenant, account, workspace and provider tuple. IDs and URIs must still pass provider authorization. The stable personal URI supplies the owner and name. [SQLite host schema](../internal/script/sqlite/schema.ddl) · [MySQL host schema](../script/mysql/schema.ddl) · [MySQL scheduled-slot migration](../script/mysql/schema_versioned.ddl)

```sql
ALTER TABLE personal_resource ADD COLUMN collection_key VARBINARY(32);
CREATE INDEX personal_collection_page ON personal_resource
    (tenant_id, account_id, workspace_id, provider_id, owner_id, kind,
     collection_key, lifecycle, updated_at, resource_id);

ALTER TABLE schedule ADD COLUMN playbook_scope BINARY(32);
ALTER TABLE schedule ADD COLUMN playbook_uri TEXT;
ALTER TABLE schedule ADD COLUMN playbook_uri_hash BINARY(32);
CREATE INDEX schedule_playbook ON schedule
    (playbook_scope, playbook_uri_hash, enabled, id);

ALTER TABLE conversation ADD COLUMN playbook_scope BINARY(32);
ALTER TABLE conversation ADD COLUMN playbook_uri TEXT;
ALTER TABLE conversation ADD COLUMN playbook_uri_hash BINARY(32);
CREATE INDEX conversation_playbook ON conversation
    (playbook_scope, playbook_uri_hash, last_activity, id);

ALTER TABLE run ADD COLUMN playbook_scope BINARY(32);
ALTER TABLE run ADD COLUMN playbook_uri TEXT;
ALTER TABLE run ADD COLUMN playbook_uri_hash BINARY(32);
ALTER TABLE run ADD COLUMN playbook_revision VARBINARY(255);
ALTER TABLE run ADD COLUMN playbook_fingerprint BINARY(32);
CREATE INDEX run_playbook_history ON run
    (playbook_scope, playbook_uri_hash, created_at, id);
```

Set `collection_key` to the bytes of `my-agents` for an explicitly saved setup. Title changes preserve its canonical URI. Shared playbooks selected for one turn can be recorded directly on the run without creating a setup. The schedule and conversation store the selection; each run stores the exact revision and fingerprint that executed. Use equality on scope and URI hash, verify the full URI, and page history by `(created_at,id)`. The provider can be external, so a foreign key from the run to a local personal revision would reject valid published playbooks. Retain or pin the referenced immutable revision according to its provider’s retention policy.

**Write and restart rules.** Each selection is either entirely NULL (legacy) or complete. Enforce this in the shared writer when storing the column group. For a playbook run, persist all five fields together at admission; set the scheduled selection on `schedule` alongside the real `agent_ref`. Use the existing unique slot key on `run(schedule_id,scheduled_for)`. A retry of a claimed slot reads that run’s pin. An interactive retry also reads the original run’s pin through its run identity. The conversation selection is only a default for subsequent turns; changing it cannot alter history. A new admission rechecks authorization and archive state. Bind `created_by_user_id` and execution identity from the existing host fields. Cadence, pending approvals, application-specific findings and proposal outcomes retain their existing owners.

**Upgrade.** Existing rows receive NULL in every added column, so prompt-only schedules keep their current behavior. Deploy readers, then writers, before enabling playbook-backed scheduling. An older scheduler must not claim an enabled playbook schedule while it ignores the selection; pause those schedules or route them exclusively to upgraded workers during rollback. Test one old schedule, two same-title setups, a concurrent edit between two slots and a retry of the earlier slot.

**DDL verification.** Applied these alterations after the personal-resource DDL on SQLite 3.53.4 and MySQL 8.0.39. Both accepted a legacy schedule supplying only ID, name and runtime agent. Scheduler admission and revision pinning still require implementation and end-to-end tests.

## Implementation sequence and exit criteria

| Phase | Owner and work | Evidence required to advance |
| --- | --- | --- |
| 1. Personal playbook | Qualify the playbook kind with the shared user provider and bind chat and Controls to its canonical URI. | Two same-name setups retain independent inputs and history. Editing through either surface creates a revision that both can reopen. |
| 2. Scheduled agent lifecycle | Core connects the stored playbook reference to the scheduler, renewal, admission and run receipt. The host exposes My Agents and history. | A browser-free run survives restart, records its revision, handles pause or revoked access, and does not duplicate a slot. Legacy schedules run normally. |
| 3. Domain pilot | The application chooses one admitted action with an existing approval binding and executable readback. An isolated frequency-cap review is the proposed first scenario for the trader product. | One configured agent yields evidence, one reviewed proposal and one decision. The approved values reopen correctly. A settings read confirms application. A later check records the outcome separately. |

## Performance, failure handling and release qualification

Measure scheduled admission, owner credential retrieval, resource resolution, data reads, model time, execution, persistence and transport separately. Compare the same fixture before and after, including many users, multiple same-name resources, large visual assets, portfolio paging and repeated runs. Verify one scoped metadata page, exact definition lookups, batched authorized dependency reads and no full catalog scan per invocation. Test source notifications, revocation, simultaneous edits and simultaneous due slots. Record query counts, definition bytes and latency for cold and warm paths.

Exercise failures through the actual HTTP/MCP boundary and through the consuming UI or scheduled run. Preserve typed causes for cancellation, expired identity, denied scope, missing resource, unsupported format, stale edit and unavailable dependency. Give users a correlated operation ID and accurate state after partial failure. Keep credentials, private definitions and customer data out of logs. A saved resource, an activated playbook, an accepted decision and a completed action each need their own observable evidence.

Before rollout, compare deployed and local Core, host, Forge and Studio revisions, resource releases and fingerprints, auth configuration, application roles, database engine, data scale and timeout boundaries. Verify an intended-user read and a scheduled run against the activated versions. Any live mutation requires separate authorization and end-to-end readback. This proposal establishes design and qualification criteria. Implementation, migration approval and production acceptance are pending.
