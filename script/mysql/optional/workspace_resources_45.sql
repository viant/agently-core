-- Optional expanded layout for sites that explicitly choose schema 45.
-- Not part of normal bootstrap. Four-column readers and writers do not require
-- these nullable columns. Applying this file does not convert existing rows.
DELIMITER $$
CREATE PROCEDURE schema_upgrade_44()
BEGIN
    IF get_schema_version() = 44 THEN
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'resource_scope'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN resource_scope CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'resource_key'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN resource_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'resource_uri'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN resource_uri TEXT NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'revision'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN revision BIGINT NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'format_version'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN format_version BIGINT NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'title'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN title TEXT NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'archived'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN archived TINYINT NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'fingerprint'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN fingerprint CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'request_key'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN request_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.COLUMNS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND COLUMN_NAME = 'request_hash'
        ) THEN
            ALTER TABLE workspace_resources ADD COLUMN request_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL;
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.STATISTICS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND INDEX_NAME = 'workspace_resources_scope_revision'
        ) THEN
            CREATE UNIQUE INDEX workspace_resources_scope_revision ON workspace_resources (resource_scope, kind, resource_key, revision);
        END IF;
        IF NOT EXISTS (
            SELECT 1 FROM information_schema.STATISTICS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workspace_resources' AND INDEX_NAME = 'workspace_resources_request'
        ) THEN
            CREATE UNIQUE INDEX workspace_resources_request ON workspace_resources (resource_scope, kind, resource_key, request_key);
        END IF;
        CALL set_schema_version(45);
    END IF;
END $$
CALL schema_upgrade_44() $$
DROP PROCEDURE schema_upgrade_44 $$
DELIMITER ;
