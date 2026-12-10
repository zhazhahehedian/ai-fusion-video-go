-- name: ListManagedStorageChoices :many
SELECT id, type, base_path, is_default, status FROM afv_storage_config WHERE deleted = 0
ORDER BY (is_default = 1 AND status = 1) DESC, id LIMIT 2;

-- name: GetManagedStorageByID :one
SELECT type, base_path FROM afv_storage_config WHERE id = ? AND deleted = 0;

-- name: LockManagedIntake :one
SELECT id, request_hash, content_hash, state, blob_id, ingest_epoch, lease_until
FROM afv_media_resource WHERE created_by = ? AND request_id = ? FOR UPDATE;

-- name: InsertManagedImage :exec
INSERT INTO afv_media_resource
(id, project_id, owner_type, owner_id, created_by, request_id, request_hash, media_kind,
 mime_type, original_name, byte_size, content_hash, width, height, state, origin, created_at, updated_at)
VALUES (?, ?, 1, ?, ?, ?, ?, 'IMAGE', ?, ?, ?, ?, ?, ?, 'STAGING', 'user', UTC_TIMESTAMP(6), UTC_TIMESTAMP(6));

-- name: BeginManagedEpoch :exec
UPDATE afv_media_resource SET state='STAGING', ingest_epoch=?, blob_id=?, last_error=NULL,
 lease_until=TIMESTAMPADD(MINUTE, 5, UTC_TIMESTAMP(6)), updated_at=UTC_TIMESTAMP(6) WHERE id=?;

-- name: InsertManagedBlob :exec
INSERT INTO afv_media_blob (id, resource_id, ingest_epoch, storage_config_id, backend, object_key,
 keyset_bytes, state, created_at) VALUES (?, ?, ?, ?, 'local', ?, ?, 'STAGING', UTC_TIMESTAMP(6));

-- name: MarkManagedReady :execrows
UPDATE afv_media_resource SET state='READY', version=version+1, lease_until=NULL, updated_at=UTC_TIMESTAMP(6)
WHERE id=? AND ingest_epoch=? AND blob_id=? AND state='STAGING';

-- name: CompleteManagedBlob :execrows
UPDATE afv_media_blob SET stored_bytes=?, state='READY' WHERE id=? AND state='STAGING';

-- name: FailManagedEpoch :execrows
UPDATE afv_media_resource SET state='FAILED', last_error='本地图片入库失败', lease_until=NULL, updated_at=UTC_TIMESTAMP(6)
WHERE id=? AND ingest_epoch=? AND blob_id=? AND state='STAGING';

-- name: OrphanManagedBlob :execrows
UPDATE afv_media_blob SET state='ORPHAN', orphaned_at=UTC_TIMESTAMP(6) WHERE id=? AND state='STAGING';

-- name: ListManagedOrphans :many
SELECT id, storage_config_id FROM afv_media_blob WHERE resource_id=? AND state='ORPHAN' ORDER BY ingest_epoch;

-- name: MarkManagedBlobPurged :exec
UPDATE afv_media_blob SET state='PURGED' WHERE id=? AND state='ORPHAN';

-- name: CountCurrentManagedEpoch :one
SELECT COUNT(*) FROM afv_media_resource WHERE id=? AND ingest_epoch=? AND blob_id=? AND state='STAGING';

-- name: GetManagedImageAccess :one
SELECT id, owner_id, project_id, version, state FROM afv_media_resource
WHERE id=? AND owner_type=1 AND media_kind='IMAGE';

-- name: GetReadyManagedContent :one
SELECT r.original_name, r.mime_type, r.byte_size, r.content_hash,
 b.id AS blob_id, b.storage_config_id, b.keyset_bytes, b.object_key
FROM afv_media_resource r JOIN afv_media_blob b ON b.id=r.blob_id AND b.resource_id=r.id AND b.ingest_epoch=r.ingest_epoch
WHERE r.id=? AND r.version=? AND r.state='READY' AND r.media_kind='IMAGE' AND r.owner_type=1 AND b.state='READY' AND b.backend='local';
