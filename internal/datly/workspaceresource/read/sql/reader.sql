SELECT r.* FROM  (SELECT p.name, COALESCE(p.data, '') AS metadata,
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
  AND JSON_EXTRACT(CAST(p.data AS CHAR), '$.archived') = 0
#end
#if($Before)
  AND p.name > $After AND p.name < $Before
#end
)  r