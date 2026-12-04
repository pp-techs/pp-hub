-- name: CreateOfficeDoc :exec
INSERT INTO node_office_docs (node_id, doc_id, kind) VALUES ($1, $2, $3);

-- name: GetOfficeDoc :one
SELECT * FROM node_office_docs WHERE node_id = $1;

-- name: QueueOfficeDocDeletion :exec
INSERT INTO office_doc_deletions (doc_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: ListDueOfficeDocDeletions :many
SELECT doc_id FROM office_doc_deletions
WHERE next_attempt_at <= now() ORDER BY next_attempt_at LIMIT 100;

-- name: DeferOfficeDocDeletion :exec
-- Backs off a minute per failed attempt, up to an hour.
UPDATE office_doc_deletions
SET attempts = attempts + 1,
    next_attempt_at = now() + LEAST(attempts + 1, 60) * interval '1 minute'
WHERE doc_id = $1;

-- name: FinishOfficeDocDeletion :exec
DELETE FROM office_doc_deletions WHERE doc_id = $1;
