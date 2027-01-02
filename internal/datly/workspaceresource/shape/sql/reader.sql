SELECT s.* FROM  (SELECT EXISTS (SELECT 1 FROM workspace_resources WHERE kind >= 'personal:v1:' AND kind < 'personal:v2:') AS has_legacy,
       COUNT(CASE WHEN c.column_name IN ('kind','name','data','updated_at') THEN 1 END) AS base_count,
       COUNT(CASE WHEN c.column_name IN ('resource_scope','resource_key','resource_uri','revision',
           'format_version','title','archived','fingerprint','request_key','request_hash') THEN 1 END) AS extended_count,
#if($MySQL)
       (SELECT COUNT(DISTINCT index_name) FROM information_schema.statistics
        WHERE table_schema = DATABASE() AND table_name = 'workspace_resources' AND non_unique = 0
          AND index_name IN ('workspace_resources_scope_revision','workspace_resources_request')) AS unique_count
FROM information_schema.columns c
WHERE c.table_schema = DATABASE() AND c.table_name = 'workspace_resources'
#else
       (SELECT COUNT(*) FROM pragma_index_list('workspace_resources')
        WHERE "unique" = 1 AND name IN ('workspace_resources_scope_revision','workspace_resources_request')) AS unique_count
FROM (SELECT name AS column_name FROM pragma_table_info('workspace_resources')) c
#end
)  s