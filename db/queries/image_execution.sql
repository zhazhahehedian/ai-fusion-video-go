-- name: LockExecutionProject :one
SELECT id FROM afv_project WHERE id = ? FOR UPDATE;

-- name: LockExecutionSubmission :one
SELECT * FROM afv_generation_submission WHERE id = ? FOR UPDATE;

-- name: GetActiveGenerationAttempt :one
SELECT a.* FROM afv_generation_attempt a
JOIN afv_remote_generation_job j ON j.active_attempt_id = a.id
WHERE j.id = ?;

-- name: LockGenerationAttempt :one
SELECT * FROM afv_generation_attempt WHERE id = ? FOR UPDATE;

-- name: MarkGenerationAttemptSubmitted :execrows
UPDATE afv_generation_attempt SET submitted_at = UTC_TIMESTAMP(6)
WHERE id = ? AND job_id = ? AND submitted_at IS NULL;

-- name: StoreAttemptReceipt :exec
UPDATE afv_generation_attempt
SET provider_task_id = ?, result_json = ?, acknowledged_at = UTC_TIMESTAMP(6)
WHERE id = ?;

-- name: CountMatchingAttemptResult :one
SELECT COUNT(*) FROM afv_generation_attempt
WHERE id = sqlc.arg(id) AND result_json = CAST(CAST(sqlc.arg(receipt) AS CHAR) AS JSON);

-- name: IngestJobReceipt :exec
UPDATE afv_remote_generation_job
SET result_json = ?, provider_task_id = ?, phase = 'INGESTING', permit_held = FALSE,
    updated_at = UTC_TIMESTAMP(6), revision = revision + 1
WHERE id = ?;

-- name: LockBoundImageItem :one
SELECT status, version FROM afv_image_item
WHERE id = ? AND task_id = ? AND deleted = 0 FOR UPDATE;

-- name: PublishBoundImageItem :execrows
UPDATE afv_image_item
SET status = 1, image_url = ?, error_msg = NULL, version = version + 1, update_time = UTC_TIMESTAMP()
WHERE id = ? AND version = ? AND status = 0 AND deleted = 0;

-- name: FailBoundImageItem :execrows
UPDATE afv_image_item SET status = 2, error_msg = ?, version = version + 1, update_time = UTC_TIMESTAMP()
WHERE id = ? AND version = ? AND status = 0 AND deleted = 0;

-- name: CountSucceededImageItems :one
SELECT COUNT(*) FROM afv_image_item WHERE task_id = ? AND deleted = 0 AND status = 1;

-- name: UpdateImageTaskAggregate :exec
UPDATE afv_image_task
SET status = ?, success_count = ?, error_msg = ?, update_time = UTC_TIMESTAMP()
WHERE id = ? AND deleted = 0;

-- name: GetJobExecutionRoute :one
SELECT s.id AS submission_id, s.kind, s.project_id, s.task_id
FROM afv_generation_submission s JOIN afv_remote_generation_job j ON j.submission_id = s.id
WHERE j.id = ?;

-- name: ListImageAggregateJobs :many
SELECT item_id, input_json, state, permit_held, error_message FROM afv_remote_generation_job
WHERE submission_id = ? ORDER BY item_index, id;
