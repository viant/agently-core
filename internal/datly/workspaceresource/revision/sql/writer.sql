SELECT r.* FROM  (SELECT kind, name, data, resource_scope, resource_key, resource_uri, revision,
       format_version, title, archived, fingerprint, request_key, request_hash
FROM workspace_resources
)  r