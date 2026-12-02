-- Proposed one-time migration for an existing Agently Core database.
-- SQLite: enable foreign_keys on the connection and run in a transaction.
-- MySQL 8: use InnoDB. DDL commits per statement; check migration progress before retry.
-- Bind identifiers/digests as bytes and write timestamps in UTC.

-- Personal resources and saved setups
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
    collection_key VARBINARY(32),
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
CREATE INDEX personal_collection_page ON personal_resource
    (tenant_id, account_id, workspace_id, provider_id, owner_id, kind,
     collection_key, lifecycle, updated_at, resource_id);

-- Playbook selection and execution history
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
