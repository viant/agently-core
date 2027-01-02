SELECT r.* FROM  (#if($Extended)
SELECT n.name, NULL AS metadata, n.resource_uri, n.resource_key, n.revision,
       n.format_version, n.title, n.archived, n.fingerprint, n.request_key, n.request_hash,
#if($MetadataOnly)
       '' AS data
#else
       n.data AS data
#end
FROM workspace_resources n
WHERE n.resource_scope = $Scope AND n.kind = $ResourceKind
#if($List)
  AND n.resource_key > $After AND n.archived = 0
  AND NOT EXISTS (
    SELECT 1 FROM workspace_resources newer
    WHERE newer.resource_scope = n.resource_scope AND newer.kind = n.kind
      AND newer.resource_key = n.resource_key AND newer.revision > n.revision
  )
#else
  AND n.resource_key = $ResourceKey
#if($ByRevision)
  AND n.revision = $Revision
#elseif($ByRequest)
  AND n.request_key = $RequestKey
#else
  AND n.revision = (
    SELECT MAX(h.revision) FROM workspace_resources h
    WHERE h.resource_scope = $Scope AND h.kind = $ResourceKind AND h.resource_key = $ResourceKey
  )
#end
#end
#if(!$NativeOnly)
UNION ALL
#end
#end
#if(!$NativeOnly)
SELECT p.name, COALESCE(p.data, '') AS metadata, '' AS resource_uri,
       SUBSTR(p.name, 1, 64) AS resource_key, CAST(SUBSTR(p.name, 65) AS SIGNED) AS revision,
       0 AS format_version, '' AS title, 0 AS archived, '' AS fingerprint,
       NULL AS request_key, '' AS request_hash,
#if($MetadataOnly)
       '' AS data
#else
       b.data AS data
#end
FROM workspace_resources p
#if(!$MetadataOnly)
JOIN workspace_resources b ON b.kind = $BodyKind AND b.name = p.name
#end
#if($ByRequest)
JOIN workspace_resources q ON q.kind = $RequestKind AND q.name = $RequestName
#if($BinaryReceipt)
    AND p.name = q.data
#else
    AND p.name = CAST(q.data AS CHAR)
#end
#end
WHERE p.kind = $Kind
#if($ByRevision)
  AND p.name = $ExactName
#end
#if($List)
  AND p.name > $After
  AND p.name IN (
    SELECT MAX(m.name) FROM workspace_resources m
    WHERE m.kind = $Kind AND m.name > $After
    GROUP BY SUBSTR(m.name, 1, 64)
  )
#if($Extended)
  AND NOT EXISTS (
    SELECT 1 FROM workspace_resources current_row
    WHERE current_row.resource_scope = $Scope AND current_row.kind = $ResourceKind
      AND current_row.resource_key = SUBSTR(p.name, 1, 64)
  )
#end
  AND JSON_EXTRACT(CAST(p.data AS CHAR), '$.archived') = 0
#end
#if($Before)
  AND p.name = (
    SELECT MAX(h.name) FROM workspace_resources h
    WHERE h.kind = $Kind AND h.name > $After AND h.name < $Before
  )
#end
#end
)  r