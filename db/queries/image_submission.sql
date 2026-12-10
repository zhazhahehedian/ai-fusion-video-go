-- name: LockImageSubmitter :one
SELECT id FROM sys_user WHERE id = ? AND status = 1 AND deleted = 0 FOR UPDATE;

-- name: GetImageSubmissionModel :one
SELECT id, code, model_protocol, capability_preset_code, comfyui_workflow_id,
       config, max_concurrency, api_config_id
FROM afv_ai_model
WHERE id = ? AND model_type = 2 AND status = 1 AND deleted = 0;

-- name: InsertQueuedImageItem :execlastid
INSERT INTO afv_image_item (task_id, status, create_time, update_time)
VALUES (?, 0, UTC_TIMESTAMP(), UTC_TIMESTAMP());

-- name: CountImageSubmissionsForTask :one
SELECT COUNT(*) FROM afv_generation_submission WHERE kind = 'IMAGE' AND task_id = ?;

-- name: CountActiveImageJobsForTask :one
SELECT COUNT(*) FROM afv_remote_generation_job j
JOIN afv_generation_submission s ON s.id = j.submission_id
WHERE s.kind = 'IMAGE' AND s.task_id = ?
  AND (j.permit_held = TRUE OR j.state NOT IN ('SUCCEEDED','PARTIAL_FAILED','FAILED','CANCELLED','UNKNOWN_SUBMISSION'));

-- name: ListImageExecutionSummaries :many
SELECT task_id, id, state, cancel_requested, actor_user_id
FROM afv_generation_submission
WHERE kind = 'IMAGE' AND task_id IN (sqlc.slice('ids'));
