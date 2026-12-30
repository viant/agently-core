SELECT r.* FROM  (SELECT p.resource_uri, p.resource_key, p.revision, p.format_version, p.title,
       p.archived, p.fingerprint, p.request_key, p.request_hash,
#if($MetadataOnly)
       '' AS data
#else
       p.data
#end
FROM workspace_resources p
WHERE p.resource_scope = $Scope AND p.kind = $Kind
#if($ByKey)
  AND p.resource_key = $ResourceKey
#end
#if($ByRevision)
  AND p.revision = $Revision
#end
#if($ByRequest)
  AND p.request_key = $RequestKey
#end
#if($HeadOnly)
  AND NOT EXISTS (
    SELECT 1 FROM workspace_resources newer
    WHERE newer.resource_scope = p.resource_scope AND newer.kind = p.kind
      AND newer.resource_key = p.resource_key AND newer.revision > p.revision
  )
#end
#if($MetadataOnly)
  AND p.archived = 0
#end
#if($HasAfter)
  AND p.resource_key > $After
#end
)  r